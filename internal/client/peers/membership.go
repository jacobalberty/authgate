package peers

// Membership is the answer to a Query. The zero value is Unknown, so that a
// missing answer cannot be mistaken for NotMember, which skips deny rules.
type Membership int

const (
	Unknown Membership = iota
	NotMember
	Member
)

// Query asks whether the peer with this IP is in this group. The fields are byte
// slices so that a request can be answered without allocating.
type Query struct {
	Group []byte
	IP    []byte
}
