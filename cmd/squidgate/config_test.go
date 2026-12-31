package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jacobalberty/authgate/internal/client/peers"
)

func TestLoadConfig(t *testing.T) {
	tests := []struct{ name, content, err string }{
		{"valid", `{"root_endpoint":"https://api.netbird.io","token":"t"}`, ""},
		{"path and trailing slash", `{"root_endpoint":"https://example.com/nb/","token":"t"}`, ""},
		{"loopback http", `{"root_endpoint":"http://127.0.0.1:8080","token":"t"}`, ""},
		{"loopback IPv6 http", `{"root_endpoint":"http://[::1]:8080","token":"t"}`, ""},
		{"localhost http", `{"root_endpoint":"http://localhost","token":"t"}`, ""},
		{"allowed http", `{"root_endpoint":"http://management","token":"t","allow_insecure_http":true}`, ""},
		{"plain http", `{"root_endpoint":"http://management","token":"t"}`, "plain http"},
		{"empty object", `{}`, "token is not set"},
		{"no endpoint", `{"token":"t"}`, "root_endpoint is not set"},
		{"no scheme", `{"root_endpoint":"api.netbird.io","token":"t"}`, "https:// URL"},
		{"other scheme", `{"root_endpoint":"ftp://api.netbird.io","token":"t"}`, "https:// URL"},
		{"no host", `{"root_endpoint":"https://","token":"t"}`, "https:// URL"},
		{"query", `{"root_endpoint":"https://api.netbird.io?a=b","token":"t"}`, "query"},
		{"credentials", `{"root_endpoint":"https://user:sekret@api.netbird.io","token":"t"}`, "credentials"},
		{"fragment", `{"root_endpoint":"https://api.netbird.io#a","token":"t"}`, "fragment"},
		{"unparsable URL", `{"root_endpoint":"https://sekret host","token":"t"}`, "not a valid URL"},
		{"token with non-ASCII character", `{"root_endpoint":"https://api.netbird.io","token":"sekret\u00a0"}`, "invalid characters"},
		{"token with newline", `{"root_endpoint":"https://api.netbird.io","token":"sekret\n"}`, "whitespace"},
		{"ttl", `{"root_endpoint":"https://api.netbird.io","token":"t","ttl":"1m"}`, ""},
		{"ttl too short", `{"root_endpoint":"https://api.netbird.io","token":"t","ttl":"1s"}`, "ttl must be"},
		{"ttl without unit", `{"root_endpoint":"https://api.netbird.io","token":"t","ttl":"30"}`, "ttl must be"},
		{"concurrency", `{"root_endpoint":"https://api.netbird.io","token":"t","concurrency":100}`, ""},
		{"negative concurrency", `{"root_endpoint":"https://api.netbird.io","token":"t","concurrency":-1}`, "negative"},
		{"concurrency not a number", `{"root_endpoint":"https://api.netbird.io","token":"t","concurrency":true}`, "error decoding"},
		{"invalid JSON", `{`, "error decoding"},
		{"trailing data", `{"root_endpoint":"https://api.netbird.io","token":"t"} x`, "error decoding"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "squidgate.json")
			if err := os.WriteFile(file, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := loadConfig(file)
			switch {
			case tt.err == "" && err != nil:
				t.Errorf("unexpected error: %v", err)
			case tt.err != "" && (err == nil || !strings.Contains(err.Error(), tt.err)):
				t.Errorf("got error %v, want one containing %q", err, tt.err)
			case err != nil && strings.Contains(err.Error(), "sekret"):
				t.Errorf("error contains the token: %v", err)
			}
		})
	}
}

func TestTTL(t *testing.T) {
	for ttl, want := range map[string]time.Duration{
		"":    peers.DefaultTTL,
		"10s": 10 * time.Second,
		"2m":  2 * time.Minute,
	} {
		c := Config{RootEndpoint: "https://api.netbird.io", Token: "t", TTL: ttl}
		if err := c.validate(); err != nil {
			t.Errorf("%q: %v", ttl, err)
		}
		if got := c.ttl(); got != want {
			t.Errorf("%q: got %v, want %v", ttl, got, want)
		}
	}
}

func TestLoadConfigMissingFile(t *testing.T) {
	for _, name := range []string{"", filepath.Join(t.TempDir(), "missing.json")} {
		if _, err := loadConfig(name); err == nil {
			t.Errorf("expected an error for %q", name)
		}
	}
}
