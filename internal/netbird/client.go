// Package netbird is a client for the part of the NetBird management API that is
// needed here.
package netbird

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

const (
	peersPath = "/api/peers"

	// requestTimeout bounds a whole API call, including reading the body.
	requestTimeout = 10 * time.Second
	// maxResponseBytes bounds how much of a response is read.
	maxResponseBytes = 64 << 20
)

// Peer is a peer in a NetBird account.
type Peer struct {
	IP               string  `json:"ip"`
	IPv6             string  `json:"ipv6"`
	Groups           []Group `json:"groups"`
	ApprovalRequired bool    `json:"approval_required"`
	LoginExpired     bool    `json:"login_expired"`
}

// Group is a group that a peer is in.
type Group struct {
	Name string `json:"name"`
}

// Client calls the NetBird management API.
type Client struct {
	peersURL      string
	authorization string
	maxBytes      int64
	http          *http.Client
}

// NewClient returns a client for the management API at endpoint. token is a
// personal access token, also that of a service user.
func NewClient(endpoint *url.URL, token string) *Client {
	return &Client{
		peersURL:      endpoint.JoinPath(peersPath).String(),
		authorization: "Token " + token,
		maxBytes:      maxResponseBytes,
		http: &http.Client{
			Timeout: requestTimeout,
			// The API does not redirect. Following one could send the token
			// somewhere other than the configured endpoint.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DialContext:           (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
				TLSHandshakeTimeout:   3 * time.Second,
				ForceAttemptHTTP2:     true,
				MaxIdleConnsPerHost:   1,
				IdleConnTimeout:       90 * time.Second,
				ExpectContinueTimeout: time.Second,
			},
		},
	}
}

// Peers returns all peers that the token may see. NetBird does not report an
// error if those are not all peers of the account.
func (c *Client) Peers(ctx context.Context) ([]Peer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.peersURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.authorization)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}

	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to get peers: %s", resp.Status)
	}
	var peers []Peer
	if err := json.NewDecoder(io.LimitReader(resp.Body, c.maxBytes)).Decode(&peers); err != nil {
		return nil, fmt.Errorf("failed to decode peers: %w", err)
	}
	return peers, nil
}
