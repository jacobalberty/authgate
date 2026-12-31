//go:build squid

// These tests run the helper under a real Squid. Run them inside the Squid image
// with test/squid.sh, or directly on a machine that has squid installed.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// helperEnv makes the test binary act as squidgate, so that Squid can start it.
const helperEnv = "SQUIDGATE_TEST_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

// Clients are told apart by their loopback address.
const (
	openPeer    = "127.0.0.2"
	blockedPeer = "127.0.0.3" // also in the open group
	spacePeer   = "127.0.0.4"
	otherPeer   = "127.0.0.5"
	unknownPeer = "127.0.0.20" // 127.0.0.2 is a prefix of this
)

const peersJSON = `[
	{"ip":"127.0.0.2","groups":[{"name":"All"},{"name":"open"}]},
	{"ip":"127.0.0.3","groups":[{"name":"All"},{"name":"open"},{"name":"block"}]},
	{"ip":"127.0.0.4","groups":[{"name":"All"},{"name":"My Group"}]},
	{"ip":"127.0.0.5","groups":[{"name":"All"}]}
]`

const squidConf = `
http_port 127.0.0.1:%[1]d
visible_hostname squidgate.test
pid_filename none
pinger_enable off
shutdown_lifetime 0 seconds
cache deny all
access_log none
cache_log %[2]s/cache.log
coredump_dir %[2]s

external_acl_type group_acl ttl=1 %[3]s children-startup=1 %%DATA %%SRC %[4]s %[2]s/squidgate.json
acl blocked external group_acl block
acl open external group_acl open
configuration_includes_quoted_values on
acl spaced external group_acl "My Group"
configuration_includes_quoted_values off

# Everyone but blocked peers. If a failed lookup counted as "not in group", this
# would let blocked peers in.
acl deny_only urlpath_regex ^/deny-only$
http_access deny deny_only blocked
http_access allow deny_only

http_access deny blocked
http_access allow open
http_access allow spaced
http_access deny all
`

// aclOptions are options of external_acl_type that match a concurrency setting
// of the helper.
const (
	withoutChannels = "children-max=2"
	withChannels    = "concurrency=50 children-max=1"
)

type squidSetup struct {
	aclOptions  string
	concurrency int
	// peers is what the NetBird API returns. The default is peersJSON.
	peers string
	// apiDown makes the NetBird API fail until squid.apiDown is changed.
	apiDown bool
}

type squid struct {
	t       *testing.T
	proxy   *url.URL
	origin  string
	dir     string
	exited  chan struct{}
	apiDown atomic.Bool
}

// startSquid runs Squid with a helper that uses a fake NetBird API.
func startSquid(t *testing.T, setup squidSetup) *squid {
	t.Helper()
	s := &squid{t: t, dir: t.TempDir(), exited: make(chan struct{})}
	s.apiDown.Store(setup.apiDown)
	api := s.startAPI(cmp.Or(setup.peers, peersJSON))
	s.origin = startServer(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "origin")
	})

	config, err := json.Marshal(configFile{RootEndpoint: api, Token: "t", Concurrency: setup.concurrency})
	if err != nil {
		t.Fatal(err)
	}
	s.write("squidgate.json", string(config))
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	s.proxy = &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", port)}
	s.run(s.write("squid.conf", fmt.Sprintf(squidConf, port, s.dir, setup.aclOptions, helper)))
	s.waitUntilListening()
	return s
}

func startServer(t *testing.T, h http.HandlerFunc) string {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

func (s *squid) startAPI(peers string) string {
	return startServer(s.t, func(w http.ResponseWriter, _ *http.Request) {
		if s.apiDown.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		io.WriteString(w, peers)
	})
}

func (s *squid) run(conf string) {
	s.t.Helper()
	cmd := exec.Command("squid", "-N", "-f", conf)
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	go func() {
		cmd.Wait()
		close(s.exited)
	}()
	s.t.Cleanup(func() {
		cmd.Process.Kill()
		<-s.exited
		if s.t.Failed() {
			s.t.Logf("cache.log:\n%s", s.log())
		}
	})
}

func (s *squid) waitUntilListening() {
	s.t.Helper()
	s.eventually("Squid did not start", func() bool {
		c, err := net.Dial("tcp", s.proxy.Host)
		if err != nil {
			return false
		}
		c.Close()
		return true
	})
}

func (s *squid) eventually(failure string, condition func() bool) {
	s.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !condition(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatal(failure)
		}
	}
}

func (s *squid) write(name, content string) string {
	s.t.Helper()
	file := filepath.Join(s.dir, name)
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		s.t.Fatal(err)
	}
	return file
}

func (s *squid) log() string {
	b, _ := os.ReadFile(filepath.Join(s.dir, "cache.log"))
	return string(b)
}

// Paths on the origin, which select the rules in squidConf.
const (
	allowRules = "/"
	denyOnly   = "/deny-only"
)

// get requests a path on the origin through Squid from the given address.
func (s *squid) get(from, path string) (int, error) {
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}
	client := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(s.proxy),
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, addr)
			},
		},
	}
	resp, err := client.Get(s.origin + path)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func (s *squid) expect(from, path string, want int) {
	s.t.Helper()
	if got, err := s.get(from, path); err != nil || got != want {
		s.t.Errorf("%s %s: got %d, %v, want %d", from, path, got, err, want)
	}
}

// expectLog checks that cache.log explains why access was denied.
func (s *squid) expectLog(want string) {
	s.t.Helper()
	if !strings.Contains(s.log(), want) {
		s.t.Errorf("cache.log does not contain %q", want)
	}
}

func (s *squid) expectRunning() {
	s.t.Helper()
	select {
	case <-s.exited:
		s.t.Error("Squid exited")
	default:
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestSquid(t *testing.T) {
	for name, setup := range map[string]squidSetup{
		"without concurrency": {aclOptions: withoutChannels},
		"with concurrency":    {aclOptions: withChannels, concurrency: 50},
	} {
		t.Run(name, func(t *testing.T) {
			s := startSquid(t, setup)
			s.expect(openPeer, allowRules, http.StatusOK)
			s.expect(blockedPeer, allowRules, http.StatusForbidden)
			s.expect(spacePeer, allowRules, http.StatusOK)
			s.expect(otherPeer, allowRules, http.StatusForbidden)
			s.expect(unknownPeer, allowRules, http.StatusForbidden)
			s.expect(otherPeer, denyOnly, http.StatusOK)
			s.expect(blockedPeer, denyOnly, http.StatusForbidden)
			s.expectRunning()
		})
	}
}

func TestSquidParallel(t *testing.T) {
	s := startSquid(t, squidSetup{aclOptions: withChannels, concurrency: 50})
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for range 20 {
				s.expect(openPeer, allowRules, http.StatusOK)
				s.expect(blockedPeer, allowRules, http.StatusForbidden)
			}
		})
	}
	wg.Wait()
	s.expectRunning()
}

// TestSquidAPIFailure checks that a failing lookup neither allows a request nor
// is remembered once the API works again.
func TestSquidAPIFailure(t *testing.T) {
	s := startSquid(t, squidSetup{aclOptions: withChannels, concurrency: 50, apiDown: true})
	s.expect(openPeer, allowRules, http.StatusForbidden)
	s.expect(blockedPeer, allowRules, http.StatusForbidden)
	s.expect(blockedPeer, denyOnly, http.StatusForbidden)
	s.expectLog("500 Internal Server Error")

	s.apiDown.Store(false)
	s.eventually("access did not recover", func() bool {
		status, _ := s.get(openPeer, allowRules)
		return status == http.StatusOK
	})
	s.expect(blockedPeer, allowRules, http.StatusForbidden)
	s.expectRunning()
}

// TestSquidRestrictedToken covers tokens that may not see all peers. NetBird
// answers those with 200 and a shorter list.
func TestSquidRestrictedToken(t *testing.T) {
	for name, peers := range map[string]string{
		"no peers":       `[]`,
		"only own peers": `[{"ip":"127.0.0.9","groups":[]}]`,
	} {
		t.Run(name, func(t *testing.T) {
			s := startSquid(t, squidSetup{aclOptions: withChannels, concurrency: 50, peers: peers})
			s.expect(blockedPeer, denyOnly, http.StatusForbidden)
			s.expect(openPeer, allowRules, http.StatusForbidden)
			s.expectLog("no peers with groups")
			s.expectRunning()
		})
	}
}

// TestSquidConcurrencyMismatch turns concurrency on in only one of the two
// configs. Squid aborts if a reply lacks the channel ID it expects.
func TestSquidConcurrencyMismatch(t *testing.T) {
	for name, setup := range map[string]squidSetup{
		"only in Squid":  {aclOptions: withChannels},
		"only in helper": {aclOptions: withoutChannels, concurrency: 50},
	} {
		t.Run(name, func(t *testing.T) {
			s := startSquid(t, setup)
			s.expect(openPeer, allowRules, http.StatusForbidden)
			s.expect(openPeer, allowRules, http.StatusForbidden)
			s.expectLog("concurrency")
			s.expectRunning()
		})
	}
}
