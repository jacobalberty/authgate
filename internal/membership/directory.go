package membership

import (
	"errors"
	"fmt"
	"time"
)

// DefaultTTL keeps the number of API calls within NetBird's default rate limit
// of 6 per minute, see minGap.
const DefaultTTL = 30 * time.Second

var errNoData = errors.New("no current peer data")

// Directory answers queries from a copy of all peers held in memory.
//
// There is no background polling: a lookup that finds the copy older than half
// its TTL starts a refresh, so an idle Directory makes no API calls.
type Directory struct {
	loader *loader
	// ttl is the age after which the copy is no longer used. It bounds how long
	// a change in NetBird can go unnoticed.
	ttl time.Duration
	// refreshAge is the age at which the copy is refreshed in the background.
	refreshAge time.Duration
}

// NewDirectory returns a Directory that uses peer data for at most ttl. Failures
// to load it are logged.
func NewDirectory(source Source, ttl time.Duration, logger Logger) *Directory {
	return &Directory{
		loader:     &loader{source: source, logger: logger, minGap: ttl / 3},
		ttl:        ttl,
		refreshAge: ttl / 2,
	}
}

// Preload starts loading the peers, so that the first lookup finds them.
func (d *Directory) Preload() {
	d.loader.refresh()
}

// Lookup answers q from memory. It does not wait and, for an IP in canonical
// form, does not allocate. If it returns Unknown without an error, the answer is
// not known yet and Wait must be used.
func (d *Directory) Lookup(q Query) (Answer, error) {
	s, age := d.usable()
	if s == nil {
		return Unknown, nil
	}
	if age >= d.refreshAge {
		d.loader.refresh()
	}
	answer, err := s.index.answer(q)
	if err == nil && answer == Unknown && age < d.loader.minGap {
		// No peer has this IP, and the data is too recent to ask again.
		return NotMember, nil
	}
	return answer, err
}

// Wait answers q after fetching current data, if it can. It returns an error
// whenever the answer is Unknown.
func (d *Directory) Wait(q Query) (Answer, error) {
	loadErr := d.loader.refreshAndWait()

	s, _ := d.usable()
	if s == nil {
		if loadErr != nil {
			return Unknown, fmt.Errorf("%w: %w", errNoData, loadErr)
		}
		return Unknown, errNoData
	}
	answer, err := s.index.answer(q)
	if err != nil || answer != Unknown {
		return answer, err
	}
	// No peer has this IP. With a failed refresh, it may be one we have not
	// heard of yet.
	if loadErr != nil {
		return Unknown, fmt.Errorf("unknown peer: %w", loadErr)
	}
	return NotMember, nil
}

// usable returns the latest snapshot and its age, or nil if there is none or it
// expired.
func (d *Directory) usable() (*snapshot, time.Duration) {
	s := d.loader.latest.Load()
	if s == nil {
		return nil, 0
	}
	age := time.Since(s.asOf)
	if age > d.ttl {
		return nil, 0
	}
	return s, age
}
