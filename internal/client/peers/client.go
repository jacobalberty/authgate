package peers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"
)

const (
	peersEndpoint = "/api/peers"

	// requestTimeout bounds a whole API call, including reading the body.
	requestTimeout = 5 * time.Second
	// maxResponseBytes bounds how much of a response is read.
	maxResponseBytes = 32 << 20
)

var (
	// ErrNoGroups means the peer was returned without any groups. Every NetBird
	// peer is in at least the "All" group, so this indicates that the token is
	// not allowed to read groups, not that the peer has none.
	ErrNoGroups = errors.New("peer has no groups, check that the token can read groups")
	// ErrPeerNotUsable means the peer is awaiting approval or its login expired.
	ErrPeerNotUsable = errors.New("peer is awaiting approval or its login has expired")
	// ErrAmbiguousPeer means more than one peer has the requested IP.
	ErrAmbiguousPeer = errors.New("more than one peer has this IP")
)

type Client interface {
	// GetPeersByIP returns the peers matching NetBird's ip filter. That filter
	// is a substring match: 100.64.0.1 also returns 100.64.0.10.
	GetPeersByIP(ctx context.Context, ip string) ([]Peer, error)
	// IsPeerInGroup reports whether the peer with exactly this IP is in group.
	// An error means membership could not be determined and must not be treated
	// as "not a member".
	IsPeerInGroup(ctx context.Context, group string, ip netip.Addr) (bool, error)
}

// New returns a client for the NetBird management API at rootEP.
func New(rootEP, token string) (Client, error) {
	root, err := url.Parse(rootEP)
	if err != nil {
		return nil, err
	}
	return &client{
		endpoint:      *root.JoinPath(peersEndpoint),
		authorization: "Bearer " + token,
		client: &http.Client{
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
				MaxIdleConnsPerHost:   2,
				IdleConnTimeout:       90 * time.Second,
				ExpectContinueTimeout: time.Second,
			},
		},
	}, nil
}

type client struct {
	endpoint      url.URL
	authorization string
	client        *http.Client
}

func (c *client) GetPeersByIP(ctx context.Context, ip string) ([]Peer, error) {
	u := c.endpoint
	u.RawQuery = url.Values{"ip": {ip}}.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.authorization)
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}

	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to get peers: %s", resp.Status)
	}
	var peers []Peer
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&peers); err != nil {
		return nil, fmt.Errorf("failed to decode peers: %w", err)
	}
	return peers, nil
}

func (c *client) IsPeerInGroup(ctx context.Context, group string, ip netip.Addr) (bool, error) {
	ip = ip.Unmap()
	peers, err := c.GetPeersByIP(ctx, ip.String())
	if err != nil {
		return false, err
	}

	var peer *Peer
	for i := range peers {
		if !peers[i].hasIP(ip) {
			continue
		}
		if peer != nil {
			return false, ErrAmbiguousPeer
		}
		peer = &peers[i]
	}

	switch {
	case peer == nil:
		return false, nil
	case peer.ApprovalRequired || peer.LoginExpired:
		return false, ErrPeerNotUsable
	case len(peer.Groups) == 0:
		return false, ErrNoGroups
	}
	for i := range peer.Groups {
		if peer.Groups[i].Name == group {
			return true, nil
		}
	}
	return false, nil
}

func (p *Peer) hasIP(ip netip.Addr) bool {
	for _, s := range [...]string{p.IP, p.IPv6} {
		if a, err := netip.ParseAddr(s); err == nil && a.Unmap() == ip {
			return true
		}
	}
	return false
}
