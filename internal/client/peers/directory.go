package peers

import (
	"context"
	"errors"
	"fmt"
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

// Source provides the peers of a NetBird account. It is implemented by Client.
type Source interface {
	Peers(context.Context) ([]Peer, error)
}

// Logger is implemented by log.Logger. It may be used from any goroutine.
type Logger interface {
	Printf(format string, args ...any)
}

// Directory answers group lookups from a copy of all peers held in memory.
//
// There is no background polling: a lookup that finds the copy older than half
// its TTL starts a refresh, so an idle Directory makes no API calls.
type Directory struct {
	source Source
	logger Logger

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
	index index
	// asOf is when the fetch started. Later changes may be missing.
	asOf time.Time
}

// NewDirectory returns a Directory that uses peer data for at most ttl. Failures
// to load it are logged.
func NewDirectory(source Source, ttl time.Duration, logger Logger) *Directory {
	return &Directory{
		source:     source,
		logger:     logger,
		ttl:        ttl,
		refreshAge: ttl / 2,
		minGap:     ttl / 3,
	}
}

// Preload starts loading the peers, so that the first lookup finds them.
func (d *Directory) Preload() {
	d.refresh()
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
	membership, err := s.index.membership(q)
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
	membership, err := s.index.membership(q)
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
	idx, err := d.load()
	if err != nil {
		d.logger.Printf("error refreshing peers: %v", err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.lastErr = err
	if err != nil {
		d.retry = min(max(2*d.retry, firstRetry), maxRetry)
		d.notBefore = time.Now().Add(d.retry)
	} else {
		d.current.Store(&snapshot{index: idx, asOf: start})
		d.retry = 0
		d.notBefore = start.Add(d.minGap)
	}
	d.inflight = nil
	close(done)
}

func (d *Directory) load() (index, error) {
	peers, err := d.source.Peers(context.Background())
	if err != nil {
		return nil, err
	}
	return newIndex(peers)
}
