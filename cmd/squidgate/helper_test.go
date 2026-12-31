package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type fakeChecker map[string][]string

func (f fakeChecker) IsPeerInGroup(_ context.Context, group string, ip netip.Addr) (bool, error) {
	groups, ok := f[ip.String()]
	if !ok {
		return false, errors.New("lookup failed")
	}
	if slices.Contains(groups, group) {
		return true, nil
	}
	return false, nil
}

func TestServeReplies(t *testing.T) {
	checker := fakeChecker{
		"100.64.0.1": {"admin", "My Group", "a+b", "100%", "Büro"},
		"fd00::1":    {"admin"},
	}
	tests := []struct{ name, in, want string }{
		{"member", "admin 100.64.0.1\n", "OK\n"},
		{"member by IPv6", "admin fd00::1\n", "OK\n"},
		{"not a member", "other 100.64.0.1\n", "ERR\n"},
		{"escaped space", "My%20Group 100.64.0.1\n", "OK\n"},
		{"plus is literal", "a+b 100.64.0.1\n", "OK\n"},
		{"escaped percent", "100%25 100.64.0.1\n", "OK\n"},
		{"escaped UTF-8", "B%C3%BCro 100.64.0.1\n", "OK\n"},
		{"invalid escape", "a%zz 100.64.0.1\n", "BH\n"},
		{"lookup error", "admin 100.64.0.2\n", "BH\n"},
		{"invalid IP", "admin -\n", "BH\n"},
		{"too few fields", "admin\n", "BH\n"},
		{"too many fields", "0 admin 100.64.0.1\n", "BH\n"},
		{"blank line keeps replies in step", "\nadmin 100.64.0.1\n", "BH\nOK\n"},
		{"no trailing newline", "admin 100.64.0.1", "OK\n"},
		{"no input", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if err := serve(t.Context(), strings.NewReader(tt.in), &out, &errOut, checker); err != nil {
				t.Fatal(err)
			}
			if out.String() != tt.want {
				t.Errorf("got %q, want %q", out.String(), tt.want)
			}
			if logged := errOut.Len() > 0; logged != strings.Contains(tt.want, "BH") {
				t.Errorf("unexpected error output %q", errOut.String())
			}
		})
	}
}

func TestServeReportsOversizedLine(t *testing.T) {
	var out, errOut bytes.Buffer
	in := strings.Repeat("a", 70_000) + "\nadmin 100.64.0.1\n"
	if err := serve(t.Context(), strings.NewReader(in), &out, &errOut, fakeChecker{}); err == nil {
		t.Fatal("expected an error")
	}
}

// TestStart covers the path from config file to reply.
func TestStart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"ip":"100.64.0.10","groups":[{"name":"admin"}]}]`))
	}))
	defer srv.Close()

	cfg, err := json.Marshal(Config{RootEndpoint: srv.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "squidgate.json")
	if err := os.WriteFile(file, cfg, 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	in := strings.NewReader("admin 100.64.0.10\nadmin 100.64.0.1\n")
	if err := start(t.Context(), in, &out, &errOut, []string{file}); err != nil {
		t.Fatal(err)
	}
	if want := "OK\nERR\n"; out.String() != want {
		t.Errorf("got %q, want %q (stderr %q)", out.String(), want, errOut.String())
	}
}
