package net_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/goccy/sheena/net"
)

// TestHTTPClientDenyRules exercises deny rules end-to-end: a host-level deny
// overrides an allow, a method-scoped deny blocks only that method, and a
// port-scoped deny blocks only that port.
func TestHTTPClientDenyRules(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok "+r.Method)
	}))
	defer srv.Close()
	host, port := serverHostPort(t, srv)

	t.Run("host deny overrides allow-all", func(t *testing.T) {
		p := net.Compile(
			[]*net.AllowPolicy{net.AllowAll().Port(port).AllowPrivateIP()},
			[]*net.DenyPolicy{net.Deny(host)},
		)
		if _, err := p.HTTPClient().Get(srv.URL); !errors.Is(err, net.ErrHostNotAllowed) {
			t.Errorf("host deny: %v", err)
		}
	})

	t.Run("method-scoped deny", func(t *testing.T) {
		p := net.Compile(
			[]*net.AllowPolicy{net.Allow(host).Header("X-K", "v").Port(port).Method("GET", "POST").AllowPrivateIP()},
			[]*net.DenyPolicy{net.Deny(host).Method("POST")},
		)
		// GET still works — the host stays reachable.
		resp, err := p.HTTPClient().Get(srv.URL)
		if err != nil {
			t.Fatalf("GET should be allowed: %v", err)
		}
		_ = resp.Body.Close()
		// POST is denied by the method-scoped deny.
		post, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("x"))
		if _, err := p.HTTPClient().Do(post); !errors.Is(err, net.ErrMethodNotAllowed) {
			t.Errorf("method deny: %v", err)
		}
	})

	t.Run("port-scoped deny", func(t *testing.T) {
		p := net.Compile(
			[]*net.AllowPolicy{net.AllowAll().AllowPrivateIP()},
			[]*net.DenyPolicy{net.Deny(host).Port(port)},
		)
		if _, err := p.HTTPClient().Get(srv.URL); !errors.Is(err, net.ErrPortNotAllowed) {
			t.Errorf("port deny: %v", err)
		}
	})
}

// TestHTTPClientRedirectAllowed asserts BlockRedirects(false) lets a cross-host
// redirect through when both hosts are allowed.
func TestHTTPClientRedirectAllowed(t *testing.T) {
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

	p := net.Compile([]*net.AllowPolicy{
		net.Allow(rHost).Port(rPort).AllowPrivateIP().BlockRedirects(false),
		net.Allow(tHost).Port(tPort).AllowPrivateIP().BlockRedirects(false),
	}, nil)
	resp, err := p.HTTPClient().Get(redir.URL)
	if err != nil {
		t.Fatalf("redirect should be followed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "landed" {
		t.Errorf("redirect target body = %q", body)
	}
}

// TestHTTPClientPerRuleDialGuard is a regression test: when two same-host allow
// rules differ by method AND private-address policy, the socket guard must run
// under the rule that authorized THIS request — not a method-agnostic re-pick.
// A GET authorized by a rule that forbids private IPs must not ride a laxer POST
// rule's AllowPrivateIP to reach loopback.
func TestHTTPClientPerRuleDialGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "reached "+r.Method)
	}))
	defer srv.Close()
	host, port := serverHostPort(t, srv) // host is loopback (127.0.0.1)

	p := net.Compile([]*net.AllowPolicy{
		net.Allow(host).Port(port).Method("POST").AllowPrivateIP(), // lax rule, first
		net.Allow(host).Port(port),                                 // GET/HEAD, no private IP
	}, nil)

	// GET is authorized by the second rule, which forbids private IPs → blocked
	// at dial even though the first rule would permit loopback.
	if _, err := p.HTTPClient().Get(srv.URL); !errors.Is(err, net.ErrPrivateAddress) {
		t.Errorf("GET to loopback should be blocked by its own rule, got %v", err)
	}
	// POST is authorized by the first rule, which permits loopback → allowed.
	post, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("x"))
	resp, err := p.HTTPClient().Do(post)
	if err != nil {
		t.Fatalf("POST should be permitted by its own rule: %v", err)
	}
	_ = resp.Body.Close()
}

// TestHTTPClientRedirectUsesSourceRule asserts blockRedirects is taken from the
// rule of the hop being redirected AWAY from (the source), not the target.
func TestHTTPClientRedirectUsesSourceRule(t *testing.T) {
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

	// Source (redir) blocks redirects (default); target opts out. The source rule
	// must win → the redirect is blocked.
	blocked := net.Compile([]*net.AllowPolicy{
		net.Allow(rHost).Port(rPort).AllowPrivateIP(),
		net.Allow(tHost).Port(tPort).AllowPrivateIP().BlockRedirects(false),
	}, nil)
	if _, err := blocked.HTTPClient().Get(redir.URL); !errors.Is(err, net.ErrRedirectBlocked) {
		t.Errorf("source rule's blockRedirects should win: %v", err)
	}

	// Source (redir) opts out of blocking; target keeps the default. The source
	// rule must win → the redirect is followed.
	allowed := net.Compile([]*net.AllowPolicy{
		net.Allow(rHost).Port(rPort).AllowPrivateIP().BlockRedirects(false),
		net.Allow(tHost).Port(tPort).AllowPrivateIP(),
	}, nil)
	resp, err := allowed.HTTPClient().Get(redir.URL)
	if err != nil {
		t.Fatalf("source rule allows the redirect: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "landed" {
		t.Errorf("redirect should have been followed: %q", body)
	}
}

// TestDialer exercises the raw Dialer: an allowed endpoint connects, an empty
// policy denies.
func TestDialer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	host, port := serverHostPort(t, srv)
	addr := srv.Listener.Addr().String()

	conn, err := compile(net.Allow(host).Port(port).AllowPrivateIP()).Dialer().Dial("tcp", addr)
	if err != nil {
		t.Fatalf("allowed dial: %v", err)
	}
	_ = conn.Close()

	if _, err := compile().Dialer().Dial("tcp", addr); err == nil {
		t.Error("empty policy should deny the dial")
	}
	// A port the policy does not list is refused even on an allowed host.
	if _, err := compile(net.Allow(host).Port(port+1).AllowPrivateIP()).Dialer().Dial("tcp", addr); err == nil {
		t.Error("unlisted port should be refused")
	}
}
