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

	"github.com/jacobalberty/authgate/internal/client/peers"
)

// Config is the content of the JSON configuration file.
type Config struct {
	RootEndpoint string `json:"root_endpoint"`
	Token        string `json:"token"`
	// AllowInsecureHTTP permits sending the token over plain HTTP to a host
	// other than this one.
	AllowInsecureHTTP bool `json:"allow_insecure_http,omitempty"`
	// Concurrency is the value of concurrency= in external_acl_type, or 0 if
	// that is not set.
	Concurrency int `json:"concurrency,omitempty"`
	// TTL is how long peer data may be used, as a duration such as "30s".
	TTL string `json:"ttl,omitempty"`
}

const minTTL = 10 * time.Second

// ttl must only be used on a validated config.
func (c *Config) ttl() time.Duration {
	if c.TTL == "" {
		return peers.DefaultTTL
	}
	d, _ := time.ParseDuration(c.TTL)
	return d
}

// loadConfig reads and validates the configuration file.
func loadConfig(filename string) (*Config, error) {
	if filename == "" {
		return nil, errors.New("config file name is empty")
	}
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("error reading config file: %w", err)
	}
	var config Config
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("error decoding config file %s: %w", filename, err)
	}
	if err := config.validate(); err != nil {
		return nil, fmt.Errorf("invalid config file %s: %w", filename, err)
	}
	return &config, nil
}

func (c *Config) validate() error {
	// Errors must not contain the token, they end up in Squid's cache.log.
	if c.Token == "" {
		return errors.New("token is not set")
	}
	if strings.ContainsFunc(c.Token, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return errors.New("token contains whitespace or invalid characters")
	}
	if c.RootEndpoint == "" {
		return errors.New("root_endpoint is not set")
	}
	u, err := url.Parse(c.RootEndpoint)
	if err != nil {
		return errors.New("root_endpoint is not a valid URL")
	}
	if u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("root_endpoint must be an https:// URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("root_endpoint must not contain credentials, a query or a fragment")
	}
	if u.Scheme == "http" && !c.AllowInsecureHTTP && !isLoopback(u.Hostname()) {
		return errors.New("root_endpoint uses plain http, which exposes the token; use https or set allow_insecure_http to true")
	}
	if c.Concurrency < 0 {
		return errors.New("concurrency must not be negative")
	}
	if c.TTL != "" {
		if d, err := time.ParseDuration(c.TTL); err != nil || d < minTTL {
			return fmt.Errorf("ttl must be a duration of at least %v, such as \"30s\"", minTTL)
		}
	}
	return nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}
