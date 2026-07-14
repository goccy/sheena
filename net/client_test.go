package net_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/sheena/net"
)

// serverHostPort returns the host and port of a test server.
func serverHostPort(t *testing.T, s *httptest.Server) (string, int) {
	t.Helper()
	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	return u.Hostname(), port
}

// compile builds an enforcing Access from allow rules (no deny rules).
func compile(rules ...*net.AllowPolicy) *net.Access { return net.Compile(rules, nil) }

func TestHTTPClientAllowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Auth-Seen", r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, "hello "+r.Method)
	}))
	defer srv.Close()
	host, port := serverHostPort(t, srv)

	// Loopback needs AllowPrivateIP; also allow the host and port.
	a := compile(net.Allow(host).Port(port).AllowPrivateIP().Header("Authorization", "Bearer tok"))
	resp, err := a.HTTPClient().Get(srv.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "hello GET" {
		t.Errorf("body = %q", body)
	}
	if resp.Header.Get("X-Auth-Seen") != "Bearer tok" {
		t.Errorf("header not injected: %q", resp.Header.Get("X-Auth-Seen"))
	}
}

func TestHTTPClientSSRFGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "secret")
	}))
	defer srv.Close()
	host, port := serverHostPort(t, srv)

	// Host allowed, but private IP not permitted → dial blocked.
	a := compile(net.Allow(host).Port(port))
	if _, err := a.HTTPClient().Get(srv.URL); err == nil {
		t.Error("expected private-address block")
	} else if !strings.Contains(err.Error(), "private") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestHTTPClientHostAndMethod(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	host, port := serverHostPort(t, srv)

	// Host not in allowlist.
	other := compile(net.Allow("example.com").Port(port).AllowPrivateIP())
	if _, err := other.HTTPClient().Get(srv.URL); !errors.Is(err, net.ErrHostNotAllowed) {
		t.Errorf("host guard: %v", err)
	}

	// Method not allowed (default GET/HEAD only).
	a := compile(net.Allow(host).Port(port).AllowPrivateIP())
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("x"))
	if _, err := a.HTTPClient().Do(req); !errors.Is(err, net.ErrMethodNotAllowed) {
		t.Errorf("method guard: %v", err)
	}
	// Port not allowed.
	badPort := compile(net.Allow(host).Port(1).AllowPrivateIP())
	if _, err := badPort.HTTPClient().Get(srv.URL); err == nil {
		t.Error("expected port block")
	}

	// Custom dial gate can veto a connection.
	gated := compile(net.Allow(host).Port(port).AllowPrivateIP().
		Dial(func(_ context.Context, _ string, _ netip.Addr, _ int) error {
			return errGate
		}))
	if _, err := gated.HTTPClient().Get(srv.URL); err == nil {
		t.Error("expected dial-gate veto")
	}
}

var errGate = errors.New("gated")

func TestHTTPClientRedirectAndCap(t *testing.T) {
	// Cross-host redirect is blocked.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "landed")
	}))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redir.Close()
	rHost, rPort := serverHostPort(t, redir)
	tHost, tPort := serverHostPort(t, target)

	a := compile(
		net.Allow(rHost).Port(rPort).AllowPrivateIP(),
		net.Allow(tHost).Port(tPort).AllowPrivateIP(),
	)
	if _, err := a.HTTPClient().Get(redir.URL); !errors.Is(err, net.ErrRedirectBlocked) {
		t.Errorf("redirect should be blocked: %v", err)
	}

	// Response-body cap truncates.
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("a", 1000))
	}))
	defer big.Close()
	bHost, bPort := serverHostPort(t, big)
	capped := compile(net.Allow(bHost).Port(bPort).AllowPrivateIP().MaxResponseBytes(10))
	resp, err := capped.HTTPClient().Get(big.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if len(body) != 10 {
		t.Errorf("body cap: got %d bytes", len(body))
	}
}
