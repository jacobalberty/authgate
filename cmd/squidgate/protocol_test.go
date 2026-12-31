package main

import (
	"bytes"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/jacobalberty/authgate/internal/membership"
)

func TestParseRequest(t *testing.T) {
	const plain, channels = false, true
	tests := []struct {
		name               string
		concurrent         bool
		line               string
		channel, group, ip string
		err                error
	}{
		{"plain", plain, "admin 100.64.0.1", "", "admin", "100.64.0.1", nil},
		{"escaped", plain, "My%20Group fd00::1", "", "My Group", "fd00::1", nil},
		{"extra whitespace", plain, "  admin \t 100.64.0.1 \r", "", "admin", "100.64.0.1", nil},
		{"numeric group", plain, "42 100.64.0.1", "", "42", "100.64.0.1", nil},
		{"empty", plain, "", "", "", "", errMalformed},
		{"no IP", plain, "admin", "", "", "", errMalformed},
		{"too many fields", plain, "admin other 100.64.0.1", "", "", "", errMalformed},
		{"unexpected channel is kept", plain, "0 admin 100.64.0.1", "0", "", "", errMalformed},
		{"invalid escape", plain, "a%zz 100.64.0.1", "", "", "", errEscape},

		{"channel", channels, "7 admin 100.64.0.1", "7", "admin", "100.64.0.1", nil},
		{"channel and numeric group", channels, "7 42 100.64.0.1", "7", "42", "100.64.0.1", nil},
		{"channel, no IP", channels, "7 admin", "7", "", "", errMalformedChannel},
		{"channel, too many fields", channels, "7 8 admin 100.64.0.1", "7", "", "", errMalformedChannel},
		{"channel, invalid escape", channels, "7 a%2 100.64.0.1", "7", "", "", errEscape},
		{"channel missing", channels, "admin 100.64.0.1", "", "", "", errMalformedChannel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := parseRequest([]byte(tt.line), tt.concurrent)
			if !errors.Is(err, tt.err) {
				t.Errorf("got error %v, want %v", err, tt.err)
			}
			if got := string(req.channel); got != tt.channel {
				t.Errorf("got channel %q, want %q", got, tt.channel)
			}
			if got := string(req.query.Group); got != tt.group {
				t.Errorf("got group %q, want %q", got, tt.group)
			}
			if got := string(req.query.IP); got != tt.ip {
				t.Errorf("got IP %q, want %q", got, tt.ip)
			}
		})
	}
}

func TestAppendReply(t *testing.T) {
	var unset membership.Answer
	tests := []struct {
		channel string
		answer  membership.Answer
		want    string
	}{
		{"", membership.Member, "OK\n"},
		{"", membership.NotMember, "ERR\n"},
		{"", membership.Unknown, "BH\n"},
		{"12", membership.Member, "12 OK\n"},
		// Anything else must not count as "not in the group".
		{"", unset, "BH\n"},
		{"", membership.Answer(99), "BH\n"},
	}
	for _, tt := range tests {
		if got := string(appendReply(nil, []byte(tt.channel), tt.answer)); got != tt.want {
			t.Errorf("%q, %v: got %q, want %q", tt.channel, tt.answer, got, tt.want)
		}
	}
}

// TestUnescapeStaysInBounds: the bytes after b belong to the next request.
func TestUnescapeStaysInBounds(t *testing.T) {
	if got, ok := unescape([]byte("a%20")[:3]); ok {
		t.Errorf("got %q for a truncated escape", got)
	}
}

// FuzzUnescape compares unescape with the standard library.
func FuzzUnescape(f *testing.F) {
	for _, s := range []string{"", "admin", "My%20Group", "100%25", "B%C3%BCro", "B%c3%bcro", "a+b", "%", "a%2", "a%zz", "a%z2", "a%2z"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		want, err := url.PathUnescape(s)
		got, ok := unescape([]byte(s))
		if ok != (err == nil) || string(got) != want {
			t.Errorf("%q: got %q, %v, want %q, %v", s, got, ok, want, err)
		}
	})
}

// FuzzParseRequest checks that no input makes it panic or return a query that
// does not have both parts.
func FuzzParseRequest(f *testing.F) {
	f.Add("7 My%20Group 100.64.0.1", true)
	f.Add("admin 100.64.0.1", false)
	f.Fuzz(func(t *testing.T, line string, concurrent bool) {
		req, err := parseRequest([]byte(line), concurrent)
		if err == nil && len(req.query.IP) == 0 {
			t.Errorf("%q: no IP and no error", line)
		}
		if bytes.ContainsAny(req.channel, " \n") && !strings.Contains(line, "\n") {
			t.Errorf("%q: got channel %q", line, req.channel)
		}
	})
}
