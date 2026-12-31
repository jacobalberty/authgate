// Package membership answers which groups a NetBird peer is in, from a copy of all
// peers that it keeps up to date.
package membership

// Answer is the result of a Query. The zero value is Unknown, so that a missing
// answer cannot be mistaken for NotMember, which skips deny rules.
type Answer int

const (
	Unknown Answer = iota
	NotMember
	Member
)

// Query asks whether the peer with this IP is in this group. The fields are byte
// slices so that a request can be answered without allocating.
type Query struct {
	Group []byte
	IP    []byte
}
