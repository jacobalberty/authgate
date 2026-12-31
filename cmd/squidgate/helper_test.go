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

// invalidIP is an IP for which fakeDirectory.Lookup fails.
const invalidIP = "-"

// fakeDirectory knows the groups of some IPs. Others need Wait, which blocks
// until release is closed and then fails.
type fakeDirectory struct {
	groups  map[string][]string
	release chan struct{}
}

func (f fakeDirectory) Lookup(q membership.Query) (membership.Answer, error) {
	groups, ok := f.groups[string(q.IP)]
	switch {
	case string(q.IP) == invalidIP:
		return membership.Unknown, errors.New("invalid IP")
	case !ok:
		return membership.Unknown, nil
	case slices.Contains(groups, string(q.Group)):
		return membership.Member, nil
	default:
		return membership.NotMember, nil
	}
}

func (f fakeDirectory) Wait(membership.Query) (membership.Answer, error) {
	<-f.release
	return membership.Unknown, errors.New("lookup failed")
}

func newFake() fakeDirectory {
	return fakeDirectory{
		groups: map[string][]string{
			"100.64.0.1": {"admin", "My Group"},
			"fd00::1":    {"admin"},
		},
		release: make(chan struct{}),
	}
}

func TestServeReplies(t *testing.T) {
	tests := []struct {
		name       string
		concurrent bool
		in, want   string
	}{
		{"member", false, "admin 100.64.0.1\n", "OK\n"},
		{"member by IPv6", false, "admin fd00::1\n", "OK\n"},
		{"not a member", false, "other 100.64.0.1\n", "ERR\n"},
		{"escaped space", false, "My%20Group 100.64.0.1\n", "OK\n"},
		{"invalid escape", false, "a%zz 100.64.0.1\n", "BH\n"},
		{"lookup error", false, "admin 100.64.0.2\n", "BH\n"},
		{"too few fields", false, "admin\n", "BH\n"},
		{"too many fields", false, "admin other 100.64.0.1\n", "BH\n"},
		{"unexpected channel is echoed", false, "0 admin 100.64.0.1\n", "0 BH\n"},
		{"blank line keeps replies in step", false, "\nadmin 100.64.0.1\n", "BH\nOK\n"},
		{"no trailing newline", false, "admin 100.64.0.1", "OK\n"},
		{"no input", false, "", ""},

		{"channel member", true, "7 My%20Group 100.64.0.1\n", "7 OK\n"},
		{"channel not a member", true, "0 other 100.64.0.1\n", "0 ERR\n"},
		{"channel lookup error", true, "12 admin 100.64.0.2\n", "12 BH\n"},
		{"channel invalid escape", true, "3 a%zz 100.64.0.1\n", "3 BH\n"},
		{"channel too few fields", true, "3 admin\n", "3 BH\n"},
		{"channel missing", true, "admin 100.64.0.1\n", "BH\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := newFake()
			close(dir.release)
			var out, errOut syncBuffer
			concurrency := 0
			if tt.concurrent {
				concurrency = 10
			}
			h := newHelper(dir, concurrency, &out, newLogger(&errOut))
			if err := h.serve(strings.NewReader(tt.in)); err != nil {
				t.Fatal(err)
			}
			if out.String() != tt.want {
				t.Errorf("got %q, want %q", out.String(), tt.want)
			}
			if logged := errOut.String() != ""; logged != strings.Contains(tt.want, "BH") {
				t.Errorf("unexpected error output %q", errOut.String())
			}
		})
	}
}

func TestLookupErrorIsAnsweredWithoutWaiting(t *testing.T) {
	var out, errOut syncBuffer
	h := newHelper(newFake(), 0, &out, newLogger(&errOut)) // Wait would block forever
	if err := h.serve(strings.NewReader("admin " + invalidIP + "\n")); err != nil {
		t.Fatal(err)
	}
	if want := "BH\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

func TestSlowLookupDoesNotBlockChannels(t *testing.T) {
	dir := newFake()
	var out, errOut syncBuffer
	h := newHelper(dir, 10, &out, newLogger(&errOut))
	in, input := io.Pipe()
	served := make(chan error)
	go func() { served <- h.serve(in) }()

	io.WriteString(input, "10 admin 100.64.0.2\n")
	io.WriteString(input, "11 admin 100.64.0.1\n12 other 100.64.0.1\n")
	const fast = "11 OK\n12 ERR\n"
	for deadline := time.Now().Add(5 * time.Second); out.String() != fast; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("got %q, want %q", out.String(), fast)
		}
	}

	// The pending request is still answered after the end of the input.
	input.Close()
	close(dir.release)
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if want := fast + "10 BH\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

// recordingDirectory never knows an answer at once, and records the requests it
// sees when release is closed.
type recordingDirectory struct {
	release chan struct{}
	mu      sync.Mutex
	seen    []string
}

func (r *recordingDirectory) Lookup(membership.Query) (membership.Answer, error) {
	return membership.Unknown, nil
}

func (r *recordingDirectory) Wait(q membership.Query) (membership.Answer, error) {
	<-r.release
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, string(q.Group)+" "+string(q.IP))
	return membership.Member, nil
}

// TestWaitingRequestsAreNotOverwritten sends more input than the read buffer
// holds while the first requests are still waiting.
func TestWaitingRequestsAreNotOverwritten(t *testing.T) {
	const requests = 1000
	var in strings.Builder
	var want, wantOut []string
	for i := range requests {
		fmt.Fprintf(&in, "%d group%d 100.64.0.%d\n", i, i, i%250)
		want = append(want, fmt.Sprintf("group%d 100.64.0.%d", i, i%250))
		wantOut = append(wantOut, fmt.Sprintf("%d OK\n", i))
	}
	dir := &recordingDirectory{release: make(chan struct{})}
	var out, errOut syncBuffer
	h := newHelper(dir, requests, &out, newLogger(&errOut))
	// Closed once all input has been read.
	source := io.MultiReader(strings.NewReader(in.String()), closeOnRead(dir.release))
	if err := h.serve(source); err != nil {
		t.Fatal(err)
	}

	got := strings.SplitAfter(strings.TrimSuffix(out.String(), "\n"), "\n")
	got[len(got)-1] += "\n"
	for _, s := range [][]string{want, wantOut, got, dir.seen} {
		slices.Sort(s)
	}
	if !slices.Equal(dir.seen, want) {
		t.Error("requests were changed while waiting")
	}
	if !slices.Equal(got, wantOut) {
		t.Error("channel IDs were changed while waiting")
	}
}

// closeOnRead is an empty reader that closes the channel when it is reached.
type closeOnRead chan struct{}

func (c closeOnRead) Read([]byte) (int, error) {
	close(c)
	return 0, io.EOF
}

// TestMoreChannelsThanConfigured checks that all requests are still answered.
func TestMoreChannelsThanConfigured(t *testing.T) {
	dir := newFake()
	var out, errOut syncBuffer
	h := newHelper(dir, 2, &out, newLogger(&errOut))
	time.AfterFunc(20*time.Millisecond, func() { close(dir.release) })
	if err := h.serve(strings.NewReader(strings.Repeat("7 admin 100.64.0.2\n", 20))); err != nil {
		t.Fatal(err)
	}
	if want := strings.Repeat("7 BH\n", 20); out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

func TestServeReportsOversizedLine(t *testing.T) {
	h := newHelper(newFake(), 0, io.Discard, newLogger(io.Discard))
	if err := h.serve(strings.NewReader(strings.Repeat("a", 70_000) + "\n")); err == nil {
		t.Fatal("expected an error")
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestServeReportsWriteError(t *testing.T) {
	h := newHelper(newFake(), 0, brokenWriter{}, newLogger(io.Discard))
	if err := h.serve(strings.NewReader("admin 100.64.0.1\n")); !errors.Is(err, io.ErrClosedPipe) {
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
	got := strings.SplitAfter(out.String(), "\n")
	slices.Sort(got) // channels may be answered in any order
	if want := []string{"", "0 OK\n", "1 ERR\n"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q (stderr %q)", got, want, errOut.String())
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
