package membership

import (
	"errors"
	"testing"

	"github.com/jacobalberty/authgate/internal/netbird"
)

func groups(names ...string) []netbird.Group {
	var groups []netbird.Group
	for _, name := range names {
		groups = append(groups, netbird.Group{Name: name})
	}
	return groups
}

func TestIndex(t *testing.T) {
	idx, err := newIndex([]netbird.Peer{
		{IP: "100.64.0.10", IPv6: "FD00:0::1", Groups: groups("All", "admin")},
		{IP: "100.64.0.30"},
		{IP: "100.64.0.40", Groups: groups("All", "admin"), ApprovalRequired: true},
		{IP: "100.64.0.50", Groups: groups("All", "admin"), LoginExpired: true},
		{IP: "100.64.0.60", Groups: groups("All", "admin")},
		{IP: "100.64.0.60", Groups: groups("All")},
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, group, ip string
		want            Answer
		err             error
	}{
		{"member", "admin", "100.64.0.10", Member, nil},
		{"not a member", "other", "100.64.0.10", NotMember, nil},
		{"group names are case sensitive", "Admin", "100.64.0.10", NotMember, nil},
		{"IPv6", "admin", "fd00::1", Member, nil},
		{"IPv6 in another form", "admin", "FD00:0:0::1", Member, nil},
		{"IPv4-mapped IPv6", "admin", "::ffff:100.64.0.10", Member, nil},
		{"prefix of a known IP", "admin", "100.64.0.1", Unknown, nil},
		{"no groups", "admin", "100.64.0.30", Unknown, errNoGroups},
		{"awaiting approval", "admin", "100.64.0.40", Unknown, errNotUsable},
		{"login expired", "admin", "100.64.0.50", Unknown, errNotUsable},
		{"duplicate IP", "admin", "100.64.0.60", Unknown, errAmbiguous},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := idx.answer(query(tt.group, tt.ip))
			if got != tt.want || !errors.Is(err, tt.err) {
				t.Errorf("got %v, %v, want %v, %v", got, err, tt.want, tt.err)
			}
		})
	}
	if got, err := idx.answer(query("admin", "-")); got != Unknown || err == nil {
		t.Errorf("invalid IP: got %v, %v", got, err)
	}
}

func TestIndexDetectsRestrictedToken(t *testing.T) {
	for name, peers := range map[string][]netbird.Peer{
		"no peers":             nil,
		"peers without groups": {{IP: "100.64.0.1"}, {IP: "100.64.0.2"}},
	} {
		if _, err := newIndex(peers); !errors.Is(err, errRestrictedToken) {
			t.Errorf("%s: got %v, want %v", name, err, errRestrictedToken)
		}
	}
}
