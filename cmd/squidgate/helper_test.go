package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacobalberty/authgate/internal/membership"
	"github.com/jacobalberty/authgate/internal/netbird"
)

// syncBuffer is a strings.Builder that can be written to concurrently.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newLogger(w io.Writer) *log.Logger {
	return log.New(w, "", 0)
}

const (
	knownIP   = "100.64.0.1" // in the groups admin and "My Group"
	unknownIP = "100.64.0.2" // needs Wait
	invalidIP = "-"          // Lookup fails
)

// fakeDirectory answers for knownIP at once. For other IPs, Wait blocks until
// release is closed.
type fakeDirectory struct {
	release chan struct{}
	// afterWait is what Wait returns. If it is Unknown, Wait fails.
	afterWait membership.Answer

	mu     sync.Mutex
	waited []string // the queries passed to Wait, as "group ip"
}

func newFakeDirectory(afterWait membership.Answer) *fakeDirectory {
	return &fakeDirectory{release: make(chan struct{}), afterWait: afterWait}
}

func (f *fakeDirectory) Lookup(q membership.Query) (membership.Answer, error) {
	switch string(q.IP) {
	case knownIP:
		if group := string(q.Group); group == "admin" || group == "My Group" {
			return membership.Member, nil
		}
		return membership.NotMember, nil
	case invalidIP:
		return membership.Unknown, errors.New("invalid IP")
	default:
		return membership.Unknown, nil
	}
}

func (f *fakeDirectory) Wait(q membership.Query) (membership.Answer, error) {
	<-f.release
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waited = append(f.waited, string(q.Group)+" "+string(q.IP))
	if f.afterWait == membership.Unknown {
		return membership.Unknown, errors.New("lookup failed")
	}
	return f.afterWait, nil
}

// Values for the concurrency argument of newHelper.
const (
	noChannels = 0
	channels   = 10
)

// serve runs a helper on the input. It returns the replies and what was logged.
func serve(t *testing.T, dir directory, concurrency int, in io.Reader) (replies, logged string) {
	t.Helper()
	var out, errOut syncBuffer
	if err := newHelper(dir, concurrency, &out, newLogger(&errOut)).serve(in); err != nil {
		t.Fatal(err)
	}
	return out.String(), errOut.String()
}

// The details of parsing are covered by TestParseRequest.
func TestServeReplies(t *testing.T) {
	tests := []struct {
		name        string
		concurrency int
		in, want    string
	}{
		{"member", noChannels, "admin 100.64.0.1\n", "OK\n"},
		{"not a member", noChannels, "other 100.64.0.1\n", "ERR\n"},
		{"escaped group", noChannels, "My%20Group 100.64.0.1\n", "OK\n"},
		{"lookup error", noChannels, "admin -\n", "BH\n"},
		{"error after waiting", noChannels, "admin 100.64.0.2\n", "BH\n"},
		{"malformed", noChannels, "admin\n", "BH\n"},
		{"unexpected channel is echoed", noChannels, "0 admin 100.64.0.1\n", "0 BH\n"},
		{"blank line keeps replies in step", noChannels, "\nadmin 100.64.0.1\n", "BH\nOK\n"},
		{"no trailing newline", noChannels, "admin 100.64.0.1", "OK\n"},
		{"no input", noChannels, "", ""},

		{"channel, member", channels, "7 admin 100.64.0.1\n", "7 OK\n"},
		{"channel, not a member", channels, "0 other 100.64.0.1\n", "0 ERR\n"},
		{"channel, lookup error", channels, "12 admin -\n", "12 BH\n"},
		{"channel, error after waiting", channels, "12 admin 100.64.0.2\n", "12 BH\n"},
		{"channel, malformed", channels, "3 admin\n", "3 BH\n"},
		{"channel missing", channels, "admin 100.64.0.1\n", "BH\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := newFakeDirectory(membership.Unknown)
			close(dir.release)
			got, logged := serve(t, dir, tt.concurrency, strings.NewReader(tt.in))
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
			if wantLog := strings.Contains(tt.want, "BH"); wantLog != (logged != "") {
				t.Errorf("unexpected log %q", logged)
			}
		})
	}
}

func TestLookupErrorIsAnsweredWithoutWaiting(t *testing.T) {
	dir := newFakeDirectory(membership.Unknown) // never released
	got, _ := serve(t, dir, noChannels, strings.NewReader("admin "+invalidIP+"\n"))
	if want := "BH\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSlowLookupDoesNotBlockChannels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := newFakeDirectory(membership.Member)
		var out syncBuffer
		h := newHelper(dir, channels, &out, newLogger(io.Discard))
		in, input := io.Pipe()
		served := make(chan error, 1)
		go func() { served <- h.serve(in) }()

		io.WriteString(input, "10 admin "+unknownIP+"\n")
		io.WriteString(input, "11 admin "+knownIP+"\n12 other "+knownIP+"\n")
		synctest.Wait()
		if got, want := out.String(), "11 OK\n12 ERR\n"; got != want {
			t.Errorf("before the slow lookup ends: got %q, want %q", got, want)
		}

		// The pending request is still answered after the end of the input.
		input.Close()
		synctest.Wait()
		close(dir.release)
		if err := <-served; err != nil {
			t.Fatal(err)
		}
		if got, want := out.String(), "11 OK\n12 ERR\n10 OK\n"; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}

// TestWaitingRequestsAreNotOverwritten sends more input than the read buffer
// holds while the first requests are still waiting.
func TestWaitingRequestsAreNotOverwritten(t *testing.T) {
	const requests = 1000
	var in, wantReplies, wantWaited []string
	for i := range requests {
		query := fmt.Sprintf("group%d 10.0.0.%d", i, i%250)
		in = append(in, fmt.Sprintf("%d %s\n", i, query))
		wantWaited = append(wantWaited, query)
		wantReplies = append(wantReplies, fmt.Sprintf("%d OK\n", i))
	}
	dir := newFakeDirectory(membership.Member)
	// Released once all input has been read.
	source := io.MultiReader(strings.NewReader(strings.Join(in, "")), closeOnRead(dir.release))
	got, _ := serve(t, dir, requests, source)

	if !equalUnordered(slices.Collect(strings.Lines(got)), wantReplies) {
		t.Error("channels were changed while waiting")
	}
	if !equalUnordered(dir.waited, wantWaited) {
		t.Error("queries were changed while waiting")
	}
}

// closeOnRead is an empty reader that closes the channel when it is reached.
type closeOnRead chan struct{}

func (c closeOnRead) Read([]byte) (int, error) {
	close(c)
	return 0, io.EOF
}

func equalUnordered(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// TestMoreChannelsThanConfigured checks that all requests are still answered.
func TestMoreChannelsThanConfigured(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := newFakeDirectory(membership.Member)
		time.AfterFunc(time.Second, func() { close(dir.release) })
		got, _ := serve(t, dir, 2, strings.NewReader(strings.Repeat("7 admin "+unknownIP+"\n", 20)))
		if want := strings.Repeat("7 OK\n", 20); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}

func TestServeReportsOversizedLine(t *testing.T) {
	h := newHelper(newFakeDirectory(membership.Unknown), noChannels, io.Discard, newLogger(io.Discard))
	if err := h.serve(strings.NewReader(strings.Repeat("a", 70_000) + "\n")); err == nil {
		t.Fatal("expected an error")
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestServeReportsWriteError(t *testing.T) {
	h := newHelper(newFakeDirectory(membership.Unknown), noChannels, brokenWriter{}, newLogger(io.Discard))
	if err := h.serve(strings.NewReader("admin " + knownIP + "\n")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("got %v", err)
	}
}

func newAPI(tb testing.TB) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`[{"ip":"100.64.0.10","groups":[{"name":"All"},{"name":"My Group"}]}]`))
	}))
	tb.Cleanup(srv.Close)
	return srv
}

func writeConfig(t *testing.T, config configFile) string {
	t.Helper()
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "squidgate.json")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// TestRun covers the path from config file to reply.
func TestRun(t *testing.T) {
	file := writeConfig(t, configFile{RootEndpoint: newAPI(t).URL, Token: "t", Concurrency: 10})

	var out, errOut syncBuffer
	in := strings.NewReader("0 My%20Group 100.64.0.10\n1 My%20Group 100.64.0.1\n")
	if err := run([]string{file}, in, &out, newLogger(&errOut)); err != nil {
		t.Fatal(err)
	}
	got := slices.Collect(strings.Lines(out.String()))
	if want := []string{"0 OK\n", "1 ERR\n"}; !equalUnordered(got, want) {
		t.Errorf("got %q, want %q (log %q)", got, want, errOut.String())
	}
}

func TestRunLoadsPeersBeforeTheFirstRequest(t *testing.T) {
	called := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		called <- struct{}{}
	}))
	defer srv.Close()
	file := writeConfig(t, configFile{RootEndpoint: srv.URL, Token: "t"})

	in, input := io.Pipe()
	done := make(chan error)
	go func() { done <- run([]string{file}, in, io.Discard, newLogger(io.Discard)) }()
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Error("peers were not loaded")
	}
	input.Close()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// newLoaded returns a helper using a real directory that has been loaded.
func newLoaded(tb testing.TB) *helper {
	endpoint, err := url.Parse(newAPI(tb).URL)
	if err != nil {
		tb.Fatal(err)
	}
	logger := newLogger(io.Discard)
	dir := membership.NewDirectory(netbird.NewClient(endpoint, "t"), time.Hour, logger)
	q := membership.Query{Group: []byte("My Group"), IP: []byte("100.64.0.10")}
	if got, err := dir.Wait(q); got != membership.Member || err != nil {
		tb.Fatal(got, err)
	}
	return newHelper(dir, 10, io.Discard, logger)
}

func TestHandleDoesNotAllocate(t *testing.T) {
	h := newLoaded(t)
	line := make([]byte, 0, 64)
	for _, request := range []string{"12 My%20Group 100.64.0.10", "12 other 100.64.0.10"} {
		if n := testing.AllocsPerRun(1000, func() { h.handle(append(line[:0], request...)) }); n != 0 {
			t.Errorf("%q: got %v allocations, want 0", request, n)
		}
	}
}

func BenchmarkHandle(b *testing.B) {
	h := newLoaded(b)
	line := make([]byte, 0, 64)
	b.ReportAllocs()
	for b.Loop() {
		h.handle(append(line[:0], "12 My%20Group 100.64.0.10"...))
	}
}
