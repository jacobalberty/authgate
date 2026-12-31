package membership

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jacobalberty/authgate/internal/netbird"
)

// fakeSource has one peer per IP.
type fakeSource struct {
	latency time.Duration

	mu     sync.Mutex
	groups map[string][]string
	err    error
	calls  int
}

func (f *fakeSource) Peers(context.Context) ([]netbird.Peer, error) {
	f.mu.Lock()
	f.calls++
	var peers []netbird.Peer
	for ip, names := range f.groups {
		peers = append(peers, netbird.Peer{IP: ip, Groups: groups(names...)})
	}
	err := f.err
	f.mu.Unlock()
	time.Sleep(f.latency)
	return peers, err
}

func (f *fakeSource) set(ip string, groups ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groups[ip] = groups
}

func (f *fakeSource) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeSource) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func query(group, ip string) Query {
	return Query{Group: []byte(group), IP: []byte(ip)}
}

// ask does what the helper does: look up, and wait if there is no answer yet.
func ask(d *Directory, group, ip string) (Answer, error) {
	answer, err := d.Lookup(query(group, ip))
	if err != nil || answer != Unknown {
		return answer, err
	}
	return d.Wait(query(group, ip))
}

func expect(t *testing.T, d *Directory, group, ip string, want Answer) {
	t.Helper()
	if got, err := ask(d, group, ip); err != nil || got != want {
		t.Errorf("%s %s: got %v, %v, want %v", group, ip, got, err, want)
	}
}

// recordingLogger keeps what is logged.
type recordingLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *recordingLogger) Printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *recordingLogger) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

func setup() (*fakeSource, *Directory, *recordingLogger) {
	api := &fakeSource{latency: 100 * time.Millisecond, groups: map[string][]string{}}
	api.set("100.64.0.10", "All", "admin")
	logger := &recordingLogger{}
	return api, NewDirectory(api, DefaultTTL, logger), logger
}

func TestLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api, d, _ := setup()
		api.set("fd00::1", "All", "v6")

		expect(t, d, "admin", "100.64.0.10", Member) // waits for the first fetch
		expect(t, d, "other", "100.64.0.10", NotMember)
		expect(t, d, "Admin", "100.64.0.10", NotMember)
		expect(t, d, "admin", "100.64.0.1", NotMember) // prefix of a known IP
		expect(t, d, "admin", "::ffff:100.64.0.10", Member)
		expect(t, d, "v6", "FD00:0:0::1", Member)
		if _, err := ask(d, "admin", "-"); err == nil {
			t.Error("expected an error for an invalid IP")
		}
		if api.count() != 1 {
			t.Errorf("got %d API calls, want 1", api.count())
		}
	})
}

func TestRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api, d, _ := setup()
		expect(t, d, "admin", "100.64.0.10", Member)
		api.set("100.64.0.10", "All")

		time.Sleep(d.refreshAge)
		// Answered from memory while the refresh runs in the background.
		if got, err := d.Lookup(query("admin", "100.64.0.10")); got != Member || err != nil {
			t.Errorf("got %v, %v", got, err)
		}
		time.Sleep(time.Second)
		expect(t, d, "admin", "100.64.0.10", NotMember)
	})
}

func TestIdleMakesNoCallsAndDoesNotServeOldData(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api, d, _ := setup()
		expect(t, d, "admin", "100.64.0.10", Member)
		api.set("100.64.0.10", "All")

		time.Sleep(time.Hour)
		if api.count() != 1 {
			t.Errorf("got %d API calls, want 1", api.count())
		}
		expect(t, d, "admin", "100.64.0.10", NotMember)
	})
}

func TestPreload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, d, _ := setup()
		d.Preload()
		time.Sleep(time.Second)
		if got, err := d.Lookup(query("admin", "100.64.0.10")); got != Member || err != nil {
			t.Errorf("got %v, %v", got, err)
		}
	})
}

// TestAgeCountsFromStartOfFetch: a change made while a fetch runs may be missing
// from its result.
func TestAgeCountsFromStartOfFetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api, d, _ := setup()
		api.latency = 5 * time.Second
		expect(t, d, "admin", "100.64.0.10", Member)

		time.Sleep(d.ttl - 2*time.Second) // ttl + 3s after the fetch started
		if got, err := d.Lookup(query("admin", "100.64.0.10")); got != Unknown || err != nil {
			t.Errorf("expired data was used: got %v, %v", got, err)
		}
	})
}

// TestWaitKeepsMinimumGap covers requests that all found an unknown IP just
// before the data was refreshed.
func TestWaitKeepsMinimumGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api, d, _ := setup()
		for range 5 {
			if got, err := d.Wait(query("admin", "100.64.0.2")); got != NotMember || err != nil {
				t.Errorf("got %v, %v", got, err)
			}
		}
		if n := api.count(); n != 1 {
			t.Errorf("got %d API calls, want 1", n)
		}
	})
}

func TestNewPeerIsFound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api, d, _ := setup()
		expect(t, d, "admin", "100.64.0.10", Member)
		api.set("100.64.0.2", "All", "admin")

		time.Sleep(d.loader.minGap)
		expect(t, d, "admin", "100.64.0.2", Member)
	})
}

func TestOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api, d, _ := setup()
		expect(t, d, "admin", "100.64.0.10", Member)
		outage := errors.New("outage")
		api.fail(outage)

		// Known peers keep working for a while, unknown ones are not reported
		// as "not a member".
		time.Sleep(d.refreshAge)
		expect(t, d, "admin", "100.64.0.10", Member)
		if _, err := ask(d, "admin", "100.64.0.2"); !errors.Is(err, outage) {
			t.Errorf("unknown peer: got error %v", err)
		}

		time.Sleep(d.ttl)
		if _, err := ask(d, "admin", "100.64.0.10"); !errors.Is(err, errNoData) || !errors.Is(err, outage) {
			t.Errorf("old data: got error %v", err)
		}

		api.fail(nil)
		time.Sleep(maxRetry)
		expect(t, d, "admin", "100.64.0.10", Member)
	})
}

func TestBackoffResetsAndFailuresAreLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api, d, logger := setup()
		outage := errors.New("outage")

		api.fail(outage)
		for range 6 { // enough to reach the longest delay
			ask(d, "admin", "100.64.0.10")
			time.Sleep(maxRetry)
		}
		if logged := logger.all(); len(logged) != 6 || !strings.Contains(logged[0], "outage") {
			t.Errorf("unexpected log %q", logged)
		}

		api.fail(nil)
		expect(t, d, "admin", "100.64.0.10", Member)
		api.fail(outage)
		time.Sleep(d.ttl + time.Second)
		if _, err := ask(d, "admin", "100.64.0.10"); err == nil {
			t.Error("expected an error")
		}

		// After a success, the first retry comes quickly again.
		api.fail(nil)
		time.Sleep(firstRetry)
		expect(t, d, "admin", "100.64.0.10", Member)
	})
}

// TestCallRate asks for a known and an unknown IP ten times per second.
func TestCallRate(t *testing.T) {
	for name, tt := range map[string]struct {
		err error
		max int
	}{
		"working": {nil, 60},                        // NetBird's default limit of 6 per minute
		"failing": {errors.New("rate limited"), 25}, // backs off to one per 30s
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api, d, _ := setup()
				api.fail(tt.err)
				for start := time.Now(); time.Since(start) < 10*time.Minute; time.Sleep(100 * time.Millisecond) {
					ask(d, "admin", "100.64.0.10")
					ask(d, "admin", "192.0.2.1")
				}
				if api.count() > tt.max {
					t.Errorf("got %d API calls in 10 minutes, want at most %d", api.count(), tt.max)
				}
			})
		})
	}
}

func TestConcurrentWaitsShareOneFetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api, d, _ := setup()
		for range 50 {
			go expect(t, d, "admin", "100.64.0.10", Member)
		}
		time.Sleep(time.Second)
		if api.count() != 1 {
			t.Errorf("got %d API calls, want 1", api.count())
		}
	})
}
