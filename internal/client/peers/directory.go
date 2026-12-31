package peers

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultRefreshInterval keeps the number of API calls below NetBird's
	// default rate limit of 6 per minute, see minGap.
	DefaultRefreshInterval = 15 * time.Second

	firstRetry = time.Second
	maxRetry   = 30 * time.Second
)

var errNoData = errors.New("no current peer data")

// Directory answers group lookups from a copy of all peers held in memory.
//
// There is no background polling: a lookup that finds the copy older than the
// refresh interval starts a refresh, so an idle Directory makes no API calls.
type Directory struct {
	fetch func(context.Context) (map[string]*peer, error)
	logf  func(format string, args ...any)

	// interval is the age at which the copy is refreshed in the background.
	interval time.Duration
	// maxAge is the age after which the copy is no longer used. It bounds how
	// long a change in NetBird can go unnoticed.
	maxAge time.Duration
	// minGap is the least time between the starts of two successful fetches.
	// Requests for unknown IPs could otherwise cause one each.
	minGap time.Duration

	current atomic.Pointer[snapshot]

	mu        sync.Mutex
	inflight  chan struct{} // closed when the running fetch ends, nil if none
	notBefore time.Time     // no fetch may start before this
	retry     time.Duration
	lastErr   error // result of the latest fetch
}

// snapshot is never modified once stored.
type snapshot struct {
	peers map[string]*peer
	// asOf is when the fetch started. Later changes may be missing.
	asOf time.Time
}

// NewDirectory returns a Directory for the NetBird management API at rootEP and
// starts loading it. logf receives failures to load and may be called at any
// time from another goroutine.
func NewDirectory(rootEP, token string, interval time.Duration, logf func(format string, args ...any)) (*Directory, error) {
	c, err := newClient(rootEP, token)
	if err != nil {
		return nil, err
	}
	d := newDirectory(c.fetch, interval, logf)
	d.refresh()
	return d, nil
}

func newDirectory(fetch func(context.Context) (map[string]*peer, error), interval time.Duration, logf func(string, ...any)) *Directory {
	return &Directory{
		fetch:    fetch,
		logf:     logf,
		interval: interval,
		maxAge:   2 * interval,
		minGap:   interval * 2 / 3,
	}
}

// Lookup reports whether the peer with this IP is in group, without waiting and,
// for an IP in canonical form, without allocating. If done is false the answer
// is not known yet and Wait must be used.
//
// An error means membership could not be determined and must not be treated as
// "not a member".
func (d *Directory) Lookup(group, ip []byte) (member, done bool, err error) {
	s := d.current.Load()
	if s == nil {
		return false, false, nil
	}
	age := time.Since(s.asOf)
	if age > d.maxAge {
		return false, false, nil
	}
	if age >= d.interval {
		d.refresh()
	}
	p, err := s.find(ip)
	if err != nil {
		return false, true, err
	}
	if p == nil {
		// Possibly a new peer, unless the data is too recent to ask again.
		return false, age < d.minGap, nil
	}
	member, err = p.in(group)
	return member, true, err
}

// Wait is like Lookup, but fetches current data first if it can.
func (d *Directory) Wait(group, ip []byte) (bool, error) {
	if done := d.refresh(); done != nil {
		<-done
	}
	d.mu.Lock()
	lastErr := d.lastErr
	d.mu.Unlock()

	s := d.current.Load()
	if s == nil || time.Since(s.asOf) > d.maxAge {
		if lastErr != nil {
			return false, fmt.Errorf("%w: %w", errNoData, lastErr)
		}
		return false, errNoData
	}
	p, err := s.find(ip)
	if err != nil {
		return false, err
	}
	if p == nil {
		// With a failed refresh, this may be a peer we have not heard of yet.
		if lastErr != nil {
			return false, fmt.Errorf("unknown peer: %w", lastErr)
		}
		return false, nil
	}
	return p.in(group)
}

func (s *snapshot) find(ip []byte) (*peer, error) {
	if p, ok := s.peers[string(ip)]; ok {
		return p, nil
	}
	// The same address can be written in other ways.
	addr, err := netip.ParseAddr(string(ip))
	if err != nil {
		return nil, err
	}
	return s.peers[addr.Unmap().String()], nil
}

func (p *peer) in(group []byte) (bool, error) {
	if p.err != nil {
		return false, p.err
	}
	if slices.Contains(p.groups, string(group)) {
		return true, nil
	}
	return false, nil
}

// refresh starts a fetch unless one is running. The returned channel is closed
// when it ends. It is nil if it is too early to fetch again.
func (d *Directory) refresh() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.inflight != nil {
		return d.inflight
	}
	now := time.Now()
	if now.Before(d.notBefore) {
		return nil
	}
	done := make(chan struct{})
	d.inflight = done
	go d.run(now, done)
	return done
}

func (d *Directory) run(start time.Time, done chan struct{}) {
	byIP, err := d.fetch(context.Background())
	if err != nil {
		d.logf("error refreshing peers: %v", err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.lastErr = err
	if err != nil {
		d.retry = min(max(2*d.retry, firstRetry), maxRetry)
		d.notBefore = time.Now().Add(d.retry)
	} else {
		d.current.Store(&snapshot{peers: byIP, asOf: start})
		d.retry = 0
		d.notBefore = start.Add(d.minGap)
	}
	d.inflight = nil
	close(done)
}
