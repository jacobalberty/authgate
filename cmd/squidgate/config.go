package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jacobalberty/authgate/internal/membership"
)

const minTTL = 10 * time.Second

// settings is a valid configuration.
type settings struct {
	endpoint *url.URL
	token    string
	// concurrency is the number of channels Squid uses, or 0 for none.
	concurrency int
	ttl         time.Duration
}

// configFile is the JSON configuration file. The settings are documented in
// docs/squidgate.md.
type configFile struct {
	RootEndpoint      string `json:"root_endpoint"`
	Token             string `json:"token"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http,omitempty"`
	Concurrency       int    `json:"concurrency,omitempty"`
	TTL               string `json:"ttl,omitempty"`
}

func loadSettings(filename string) (settings, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return settings{}, fmt.Errorf("error reading config file: %w", err)
	}
	var file configFile
	if err := json.Unmarshal(data, &file); err != nil {
		return settings{}, fmt.Errorf("error decoding config file %s: %w", filename, err)
	}
	s, err := file.parse()
	if err != nil {
		return settings{}, fmt.Errorf("invalid config file %s: %w", filename, err)
	}
	return s, nil
}

// parse checks and converts the settings. Its errors must not contain the token,
// because they end up in Squid's cache.log.
func (f configFile) parse() (settings, error) {
	if err := checkToken(f.Token); err != nil {
		return settings{}, err
	}
	endpoint, err := parseEndpoint(f.RootEndpoint, f.AllowInsecureHTTP)
	if err != nil {
		return settings{}, err
	}
	if f.Concurrency < 0 {
		return settings{}, errors.New("concurrency must not be negative")
	}
	ttl, err := parseTTL(f.TTL)
	if err != nil {
		return settings{}, err
	}
	return settings{
		endpoint:    endpoint,
		token:       f.Token,
		concurrency: f.Concurrency,
		ttl:         ttl,
	}, nil
}

func checkToken(token string) error {
	if token == "" {
		return errors.New("token is not set")
	}
	if strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return errors.New("token contains whitespace or invalid characters")
	}
	return nil
}

func parseEndpoint(endpoint string, allowInsecureHTTP bool) (*url.URL, error) {
	if endpoint == "" {
		return nil, errors.New("root_endpoint is not set")
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		// Not err itself, which has the URL and any password in it.
		return nil, errors.New("root_endpoint is not a valid URL")
	}
	if u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("root_endpoint must be an https:// URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("root_endpoint must not contain credentials, a query or a fragment")
	}
	if u.Scheme == "http" && !allowInsecureHTTP && !isLoopback(u.Hostname()) {
		return nil, errors.New("root_endpoint uses plain http, which exposes the token; use https or set allow_insecure_http to true")
	}
	return u, nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func parseTTL(ttl string) (time.Duration, error) {
	if ttl == "" {
		return membership.DefaultTTL, nil
	}
	d, err := time.ParseDuration(ttl)
	if err != nil || d < minTTL {
		return 0, fmt.Errorf("ttl must be a duration of at least %v, such as \"30s\"", minTTL)
	}
	return d, nil
}
