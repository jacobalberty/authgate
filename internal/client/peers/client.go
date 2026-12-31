// Package peers answers which groups a NetBird peer is in.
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
	"slices"
	"time"
)

const (
	peersEndpoint = "/api/peers"

	// requestTimeout bounds a whole API call, including reading the body.
	requestTimeout = 10 * time.Second
	// maxResponseBytes bounds how much of a response is read.
	maxResponseBytes = 64 << 20
)

var (
	// ErrNoGroups means the peer was returned without any groups. Every NetBird
	// peer is in at least the "All" group, so this indicates that the token is
	// not allowed to read groups, not that the peer has none.
	ErrNoGroups = errors.New("peer has no groups, check that the token can read groups")
	// ErrRestrictedToken means that no groups were returned for any peer, or no
	// peers at all. NetBird does not report an error to a token that may not see
	// everything: it leaves out other users' peers, or the groups. Without this
	// check, peers that were left out would count as not in any group.
	ErrRestrictedToken = errors.New("the API returned no peers with groups, check that the token can read all peers and groups")
	// ErrPeerNotUsable means the peer is awaiting approval or its login expired.
	ErrPeerNotUsable = errors.New("peer is awaiting approval or its login has expired")
	// ErrAmbiguousPeer means more than one peer has the requested IP.
	ErrAmbiguousPeer = errors.New("more than one peer has this IP")
)

// apiPeer is the part of a peer in the NetBird API that is needed here.
type apiPeer struct {
	IP     string `json:"ip"`
	IPv6   string `json:"ipv6"`
	Groups []struct {
		Name string `json:"name"`
	} `json:"groups"`
	ApprovalRequired bool `json:"approval_required"`
	LoginExpired     bool `json:"login_expired"`
}

// peer is what a lookup needs to know. It is never modified once created.
type peer struct {
	groups []string
	// err is set if membership of this peer must not be reported.
	err error
}

type client struct {
	endpoint      string
	authorization string
	maxBytes      int64
	http          *http.Client
}

func newClient(rootEP, token string) (*client, error) {
	root, err := url.Parse(rootEP)
	if err != nil {
		return nil, err
	}
	return &client{
		endpoint:      root.JoinPath(peersEndpoint).String(),
		authorization: "Bearer " + token,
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
	}, nil
}

// fetch returns all peers, keyed by the canonical text form of their IPs.
func (c *client) fetch(ctx context.Context) (map[string]*peer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint, nil)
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
	var list []apiPeer
	if err := json.NewDecoder(io.LimitReader(resp.Body, c.maxBytes)).Decode(&list); err != nil {
		return nil, fmt.Errorf("failed to decode peers: %w", err)
	}
	if !slices.ContainsFunc(list, func(p apiPeer) bool { return len(p.Groups) > 0 }) {
		return nil, ErrRestrictedToken
	}
	return index(list), nil
}

func index(list []apiPeer) map[string]*peer {
	byIP := make(map[string]*peer, len(list))
	for i := range list {
		p := &peer{}
		switch {
		case list[i].ApprovalRequired || list[i].LoginExpired:
			p.err = ErrPeerNotUsable
		case len(list[i].Groups) == 0:
			p.err = ErrNoGroups
		default:
			p.groups = make([]string, len(list[i].Groups))
			for j := range list[i].Groups {
				p.groups[j] = list[i].Groups[j].Name
			}
		}
		for _, s := range [...]string{list[i].IP, list[i].IPv6} {
			ip, err := netip.ParseAddr(s)
			if err != nil {
				continue // most peers have no IPv6 address
			}
			key := ip.Unmap().String()
			if _, exists := byIP[key]; exists {
				byIP[key] = &peer{err: ErrAmbiguousPeer}
				continue
			}
			byIP[key] = p
		}
	}
	return byIP
}
