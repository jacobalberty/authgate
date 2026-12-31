package peers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

type fakePeer map[string]any

func named(groups ...string) []map[string]string {
	out := []map[string]string{{"name": "All"}}
	for _, g := range groups {
		out = append(out, map[string]string{"name": g})
	}
	return out
}

// newAPI mimics GET /api/peers, including that NetBird implements the ip filter
// as "ip LIKE '%<ip>%' OR ipv6 LIKE '%<ip>%'".
func newAPI(t *testing.T, all ...fakePeer) Client {
	t.Helper()
	return newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer nbp_test" {
			t.Errorf("unexpected Authorization header %q", got)
		}
		filter := r.URL.Query().Get("ip")
		matches := []fakePeer{}
		for _, p := range all {
			v4, _ := p["ip"].(string)
			v6, _ := p["ipv6"].(string)
			if strings.Contains(v4, filter) || strings.Contains(v6, filter) {
				matches = append(matches, p)
			}
		}
		json.NewEncoder(w).Encode(matches)
	})
}

func newClient(t *testing.T, h http.HandlerFunc) Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, "nbp_test")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestIsPeerInGroup(t *testing.T) {
	c := newAPI(t,
		fakePeer{"ip": "100.64.0.10", "groups": named("admin")},
		fakePeer{"ip": "100.64.0.2", "ipv6": "fd00::2", "groups": named("open")},
		fakePeer{"ip": "100.64.0.20", "ipv6": "fd00::20", "groups": named("block")},
		fakePeer{"ip": "100.64.0.30", "groups": []string{}},
		fakePeer{"ip": "100.64.0.40", "groups": named("open"), "approval_required": true},
		fakePeer{"ip": "100.64.0.50", "groups": named("open"), "login_expired": true},
		fakePeer{"ip": "100.64.0.60", "groups": named("open")},
		fakePeer{"ip": "100.64.0.60", "groups": named("block")},
	)
	tests := []struct {
		name, group, ip string
		want            bool
		err             error
	}{
		{name: "exact match", group: "admin", ip: "100.64.0.10", want: true},
		{name: "only a longer IP matches the filter", group: "admin", ip: "100.64.0.1"},
		{name: "exact peer among several matches", group: "open", ip: "100.64.0.2", want: true},
		{name: "group of another match", group: "block", ip: "100.64.0.2"},
		{name: "IPv6", group: "open", ip: "fd00::2", want: true},
		{name: "IPv4-mapped IPv6", group: "open", ip: "::ffff:100.64.0.2", want: true},
		{name: "unknown peer", group: "open", ip: "192.0.2.1"},
		{name: "group names are case sensitive", group: "Admin", ip: "100.64.0.10"},
		{name: "groups not readable", group: "block", ip: "100.64.0.30", err: ErrNoGroups},
		{name: "awaiting approval", group: "open", ip: "100.64.0.40", err: ErrPeerNotUsable},
		{name: "login expired", group: "open", ip: "100.64.0.50", err: ErrPeerNotUsable},
		{name: "duplicate IP", group: "open", ip: "100.64.0.60", err: ErrAmbiguousPeer},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := c.IsPeerInGroup(t.Context(), tt.group, netip.MustParseAddr(tt.ip))
			if !errors.Is(err, tt.err) {
				t.Fatalf("got error %v, want %v", err, tt.err)
			}
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsPeerInGroupReportsFailures(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	tests := map[string]http.HandlerFunc{
		"unauthorized": status(http.StatusUnauthorized),
		"rate limited": status(http.StatusTooManyRequests),
		"server error": status(http.StatusInternalServerError),
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		},
		"invalid JSON": func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("<html>")) },
		"truncated": func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(`[{"ip":"100.64.0.1","groups":[{"name":"open"}`))
		},
	}
	for name, h := range tests {
		t.Run(name, func(t *testing.T) {
			ok, err := newClient(t, h).IsPeerInGroup(t.Context(), "open", netip.MustParseAddr("100.64.0.1"))
			if err == nil || ok {
				t.Errorf("got %v, %v, want an error", ok, err)
			}
		})
	}
}

func TestRequestTimeout(t *testing.T) {
	release := make(chan struct{})
	c := newClient(t, func(http.ResponseWriter, *http.Request) { <-release })
	defer close(release)
	c.(*client).client.Timeout = 50 * time.Millisecond

	start := time.Now()
	if _, err := c.IsPeerInGroup(t.Context(), "open", netip.MustParseAddr("100.64.0.1")); err == nil {
		t.Fatal("expected a timeout")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestEndpointPath(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.Write([]byte("[]"))
	}))
	defer srv.Close()

	for root, want := range map[string]string{
		"":         "/api/peers",
		"/":        "/api/peers",
		"/netbird": "/netbird/api/peers",
	} {
		c, err := New(srv.URL+root, "t")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.GetPeersByIP(t.Context(), "100.64.0.1"); err != nil {
			t.Fatal(err)
		}
		if path != want {
			t.Errorf("root %q: got path %q, want %q", root, path, want)
		}
	}
}
