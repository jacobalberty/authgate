package membership

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jacobalberty/authgate/internal/netbird"
)

const (
	firstRetry = time.Second
	maxRetry   = 30 * time.Second
)

// Source provides the peers of a NetBird account. It is implemented by
// netbird.Client.
type Source interface {
	Peers(context.Context) ([]netbird.Peer, error)
}

// Logger is implemented by log.Logger. It may be used from any goroutine.
type Logger interface {
	Printf(format string, args ...any)
}

// loader keeps the latest snapshot. It decides when a new one may be fetched:
// one at a time, not too soon after the last one, and ever later after repeated
// failures.
type loader struct {
	source Source
	logger Logger
	// minGap is the least time between the starts of two successful fetches.
	// Requests for unknown IPs could otherwise cause one each.
	minGap time.Duration

	latest atomic.Pointer[snapshot] // nil until a fetch succeeds

	mu        sync.Mutex
	inflight  chan struct{} // closed when the running fetch ends, nil if none
	notBefore time.Time     // no fetch may start before this
	retry     time.Duration
	lastErr   error // result of the latest fetch
}

// snapshot is never modified once stored.
type snapshot struct {
	index index
	// asOf is when the fetch started. Later changes may be missing.
	asOf time.Time
}

// refresh starts a fetch unless one is running. The returned channel is closed
// when it ends. It is nil if it is too early to fetch again.
func (l *loader) refresh() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inflight != nil {
		return l.inflight
	}
	start := time.Now()
	if start.Before(l.notBefore) {
		return nil
	}
	done := make(chan struct{})
	l.inflight = done
	go func() {
		defer close(done)
		idx, err := l.fetch()
		l.finish(start, idx, err)
	}()
	return done
}

// refreshAndWait is like refresh, but waits for the fetch. It returns the error
// of the latest fetch, also if it was too early for another one.
func (l *loader) refreshAndWait() error {
	if done := l.refresh(); done != nil {
		<-done
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastErr
}

func (l *loader) fetch() (index, error) {
	peers, err := l.source.Peers(context.Background())
	if err != nil {
		return nil, err
	}
	return newIndex(peers)
}

// finish records the result of a fetch and when the next one may start.
func (l *loader) finish(start time.Time, idx index, err error) {
	if err != nil {
		l.logger.Printf("error refreshing peers: %v", err)
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	l.inflight = nil
	l.lastErr = err
	if err != nil {
		l.retry = min(max(2*l.retry, firstRetry), maxRetry)
		l.notBefore = time.Now().Add(l.retry)
		return
	}
	l.latest.Store(&snapshot{index: idx, asOf: start})
	l.retry = 0
	l.notBefore = start.Add(l.minGap)
}
