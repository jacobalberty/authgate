package membership

import (
	"errors"
	"net/netip"
	"slices"

	"github.com/jacobalberty/authgate/internal/netbird"
)

var (
	// errRestrictedToken means that no groups were returned for any peer, or no
	// peers at all. NetBird does not report an error to a token that may not see
	// everything: it leaves out other users' peers, or the groups. Without this
	// check, peers that were left out would count as not in any group.
	errRestrictedToken = errors.New("the API returned no peers with groups, check that the token can read all peers and groups")
	// errNoGroups means the peer was returned without any groups, although every
	// NetBird peer is in at least the "All" group.
	errNoGroups = errors.New("peer has no groups, check that the token can read groups")
	// errNotUsable means the peer is awaiting approval or its login expired.
	errNotUsable = errors.New("peer is awaiting approval or its login has expired")
	// errAmbiguous means more than one peer has the requested IP.
	errAmbiguous = errors.New("more than one peer has this IP")
)

// index finds peers by the canonical text form of their IPs.
type index map[string]*entry

// entry is what a lookup needs to know about a peer.
type entry struct {
	groups []string
	// err is set if the groups of this peer must not be relied on.
	err error
}

func newIndex(peers []netbird.Peer) (index, error) {
	if !slices.ContainsFunc(peers, func(p netbird.Peer) bool { return len(p.Groups) > 0 }) {
		return nil, errRestrictedToken
	}
	idx := make(index, len(peers))
	for _, p := range peers {
		e := newEntry(p)
		idx.add(p.IP, e)
		idx.add(p.IPv6, e)
	}
	return idx, nil
}

func newEntry(p netbird.Peer) *entry {
	if p.ApprovalRequired || p.LoginExpired {
		return &entry{err: errNotUsable}
	}
	if len(p.Groups) == 0 {
		return &entry{err: errNoGroups}
	}
	e := &entry{groups: make([]string, len(p.Groups))}
	for i, g := range p.Groups {
		e.groups[i] = g.Name
	}
	return e
}

func (idx index) add(ip string, e *entry) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return // most peers have no IPv6 address
	}
	key := canonical(addr)
	if _, exists := idx[key]; exists {
		e = &entry{err: errAmbiguous}
	}
	idx[key] = e
}

// answer returns Unknown without an error if no peer has the IP.
func (idx index) answer(q Query) (Answer, error) {
	e, err := idx.find(q.IP)
	if err != nil || e == nil {
		return Unknown, err
	}
	if e.err != nil {
		return Unknown, e.err
	}
	if slices.Contains(e.groups, string(q.Group)) {
		return Member, nil
	}
	return NotMember, nil
}

// find returns nil if no peer has the IP.
func (idx index) find(ip []byte) (*entry, error) {
	if e, ok := idx[string(ip)]; ok {
		return e, nil
	}
	// The same address can be written in other ways.
	addr, err := netip.ParseAddr(string(ip))
	if err != nil {
		return nil, err
	}
	return idx[canonical(addr)], nil
}

func canonical(addr netip.Addr) string {
	return addr.Unmap().String()
}
