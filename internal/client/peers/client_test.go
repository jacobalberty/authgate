package peers

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testClient(t *testing.T, root string, h http.HandlerFunc) *client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := newClient(srv.URL+root, "nbp_test")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// onePeer is the shortest response that is accepted.
const onePeer = `[{"ip":"100.64.0.1","groups":[{"name":"All"}]}]`

func body(s string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(s)) }
}

func TestFetch(t *testing.T) {
	c := testClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer nbp_test" {
			t.Errorf("unexpected Authorization header %q", got)
		}
		if r.URL.RawQuery != "" {
			t.Errorf("unexpected query %q", r.URL.RawQuery)
		}
		w.Write([]byte(`[
			{"id":"a","ip":"100.64.0.1","ipv6":"FD00:0::1","last_seen":"2026-01-01T00:00:00Z","groups":[{"id":"g","name":"All"},{"id":"h","name":"admin"}]},
			{"ip":"100.64.0.30","groups":[]},
			{"ip":"100.64.0.40","groups":[{"name":"All"}],"approval_required":true},
			{"ip":"100.64.0.50","groups":[{"name":"All"}],"login_expired":true},
			{"ip":"100.64.0.60","groups":[{"name":"All"}]},
			{"ip":"100.64.0.60","groups":[{"name":"All"}]},
			{"ip":"","groups":[{"name":"All"}]}
		]`))
	})
	byIP, err := c.fetch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]error{
		"100.64.0.1":  nil,
		"fd00::1":     nil,
		"100.64.0.30": ErrNoGroups,
		"100.64.0.40": ErrPeerNotUsable,
		"100.64.0.50": ErrPeerNotUsable,
		"100.64.0.60": ErrAmbiguousPeer,
	}
	if len(byIP) != len(want) {
		t.Errorf("got %d IPs, want %d", len(byIP), len(want))
	}
	for ip, wantErr := range want {
		p := byIP[ip]
		if p == nil {
			t.Errorf("%s is missing", ip)
			continue
		}
		wantMembership := Member
		if wantErr != nil {
			wantMembership = Unknown
		}
		if got, err := p.membership([]byte("admin")); !errors.Is(err, wantErr) || got != wantMembership {
			t.Errorf("%s: got %v, %v, want %v, %v", ip, got, err, wantMembership, wantErr)
		}
	}
}

func TestFetchDetectsRestrictedToken(t *testing.T) {
	for name, response := range map[string]string{
		"no peers":             `[]`,
		"null":                 `null`,
		"peers without groups": `[{"ip":"100.64.0.1","groups":[]},{"ip":"100.64.0.2"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := testClient(t, "", body(response)).fetch(t.Context()); !errors.Is(err, ErrRestrictedToken) {
				t.Errorf("got %v, want %v", err, ErrRestrictedToken)
			}
		})
	}
}

func TestFetchReportsFailures(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	for name, h := range map[string]http.HandlerFunc{
		"unauthorized": status(http.StatusUnauthorized),
		"rate limited": status(http.StatusTooManyRequests),
		"server error": status(http.StatusInternalServerError),
		// The body is valid, so only the status shows that this is no answer.
		"redirect": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(http.StatusFound)
			w.Write([]byte(onePeer))
		},
		"invalid JSON": body("<html>"),
		"truncated":    body(`[{"ip":"100.64.0.1","groups":[{"name":"open"}`),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := testClient(t, "", h).fetch(t.Context()); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

// TestRedirectIsNotFollowed makes sure the token stays with the configured
// endpoint.
func TestRedirectIsNotFollowed(t *testing.T) {
	c := testClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			t.Error("redirect was followed")
			w.Write([]byte(onePeer))
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	if _, err := c.fetch(t.Context()); err == nil {
		t.Error("expected an error")
	}
}

func TestFetchLimitsResponseSize(t *testing.T) {
	c := testClient(t, "", body(strings.Repeat(" ", 1000)+onePeer))
	if _, err := c.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.maxBytes = 1000
	if _, err := c.fetch(t.Context()); err == nil {
		t.Error("expected an error for a response over the limit")
	}
}

func TestFetchTimeout(t *testing.T) {
	release := make(chan struct{})
	c := testClient(t, "", func(http.ResponseWriter, *http.Request) { <-release })
	defer close(release)
	if c.http.Timeout != requestTimeout {
		t.Errorf("got timeout %v, want %v", c.http.Timeout, requestTimeout)
	}
	c.http.Timeout = 50 * time.Millisecond

	start := time.Now()
	if _, err := c.fetch(t.Context()); err == nil {
		t.Fatal("expected a timeout")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestEndpointPath(t *testing.T) {
	for root, want := range map[string]string{
		"":         "/api/peers",
		"/":        "/api/peers",
		"/netbird": "/netbird/api/peers",
	} {
		c := testClient(t, root, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != want {
				t.Errorf("root %q: got path %q, want %q", root, r.URL.Path, want)
			}
			w.Write([]byte(onePeer))
		})
		if _, err := c.fetch(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
