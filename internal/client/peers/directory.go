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
	// DefaultTTL keeps the number of API calls within NetBird's default rate
	// limit of 6 per minute, see minGap.
	DefaultTTL = 30 * time.Second

	firstRetry = time.Second
	maxRetry   = 30 * time.Second
)

var errNoData = errors.New("no current peer data")

// Directory answers group lookups from a copy of all peers held in memory.
//
// There is no background polling: a lookup that finds the copy older than half
// its TTL starts a refresh, so an idle Directory makes no API calls.
type Directory struct {
	fetch func(context.Context) (map[string]*peer, error)
	logf  func(format string, args ...any)

	// ttl is the age after which the copy is no longer used. It bounds how long
	// a change in NetBird can go unnoticed.
	ttl time.Duration
	// refreshAge is the age at which the copy is refreshed in the background.
	refreshAge time.Duration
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
func NewDirectory(rootEP, token string, ttl time.Duration, logf func(format string, args ...any)) (*Directory, error) {
	c, err := newClient(rootEP, token)
	if err != nil {
		return nil, err
	}
	d := newDirectory(c.fetch, ttl, logf)
	d.refresh()
	return d, nil
}

func newDirectory(fetch func(context.Context) (map[string]*peer, error), ttl time.Duration, logf func(string, ...any)) *Directory {
	return &Directory{
		fetch:      fetch,
		logf:       logf,
		ttl:        ttl,
		refreshAge: ttl / 2,
		minGap:     ttl / 3,
	}
}

// Lookup answers q from memory. It does not wait and, for an IP in canonical
// form, does not allocate. If it returns Unknown without an error, the answer is
// not known yet and Wait must be used.
func (d *Directory) Lookup(q Query) (Membership, error) {
	s, age := d.usable()
	if s == nil {
		return Unknown, nil
	}
	if age >= d.refreshAge {
		d.refresh()
	}
	membership, err := s.membership(q)
	if err == nil && membership == Unknown && age < d.minGap {
		// No peer has this IP, and the data is too recent to ask again.
		return NotMember, nil
	}
	return membership, err
}

// Wait answers q after fetching current data, if it can. It returns an error
// whenever the answer is Unknown.
func (d *Directory) Wait(q Query) (Membership, error) {
	if done := d.refresh(); done != nil {
		<-done
	}
	d.mu.Lock()
	lastErr := d.lastErr
	d.mu.Unlock()

	s, _ := d.usable()
	if s == nil {
		if lastErr != nil {
			return Unknown, fmt.Errorf("%w: %w", errNoData, lastErr)
		}
		return Unknown, errNoData
	}
	membership, err := s.membership(q)
	if err != nil || membership != Unknown {
		return membership, err
	}
	// No peer has this IP. With a failed refresh, it may be one we have not
	// heard of yet.
	if lastErr != nil {
		return Unknown, fmt.Errorf("unknown peer: %w", lastErr)
	}
	return NotMember, nil
}

// usable returns the current snapshot and its age, or nil if there is none or it
// expired.
func (d *Directory) usable() (*snapshot, time.Duration) {
	s := d.current.Load()
	if s == nil {
		return nil, 0
	}
	age := time.Since(s.asOf)
	if age > d.ttl {
		return nil, 0
	}
	return s, age
}

// membership returns Unknown without an error if no peer has the IP.
func (s *snapshot) membership(q Query) (Membership, error) {
	p, err := s.find(q.IP)
	if err != nil || p == nil {
		return Unknown, err
	}
	return p.membership(q.Group)
}

// find returns nil if no peer has the IP.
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

func (p *peer) membership(group []byte) (Membership, error) {
	if p.err != nil {
		return Unknown, p.err
	}
	if slices.Contains(p.groups, string(group)) {
		return Member, nil
	}
	return NotMember, nil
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
