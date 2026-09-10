package net_test

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/goccy/sheena/net"
)

func TestEmptyPolicyDenies(t *testing.T) {
	p := net.Compile(nil, nil)
	if p.Enabled() || p.AllowsHost("example.com") {
		t.Error("empty policy should permit nothing")
	}
	// A policy with only deny rules has no allow rule → still disabled.
	d := net.Compile(nil, []*net.DenyPolicy{net.Deny("x.com")})
	if d.Enabled() {
		t.Error("deny-only policy has no allow rules and should be disabled")
	}
	// A nil *Access denies everything without panicking.
	var nilp *net.Access
	if nilp.Enabled() || nilp.AllowsHost("x") {
		t.Error("nil Access should deny")
	}
}

func TestAllowHostWildcards(t *testing.T) {
	cases := []struct {
		pattern string
		host    string
		want    bool
	}{
		{"example.com", "example.com", true},
		{"example.com", "EXAMPLE.COM", true},       // case-insensitive
		{"example.com", "example.com.", true},      // trailing dot ignored
		{"example.com", "www.example.com", false},  // exact only
		{"*.example.com", "a.example.com", true},   // subdomain
		{"*.example.com", "a.b.example.com", true}, // any depth
		{"*.example.com", "example.com", false},    // not the apex
		{"*.example.com", "notexample.com", false}, // must be a real subdomain
		{"example.*", "example.org", true},         // single trailing label
		{"example.*", "example.co.uk", false},      // only one label
		{"example.*", "example.", false},           // no empty label
		{"*", "anything.test", true},               // global
	}
	for _, c := range cases {
		p := net.Compile([]*net.AllowPolicy{net.Allow(c.pattern)}, nil)
		if got := p.AllowsHost(c.host); got != c.want {
			t.Errorf("Allow(%q).AllowsHost(%q) = %v, want %v", c.pattern, c.host, got, c.want)
		}
	}
}

func TestAllowAll(t *testing.T) {
	p := net.Compile([]*net.AllowPolicy{net.AllowAll()}, nil)
	if !p.Enabled() || !p.AllowsHost("anything.test") {
		t.Error("AllowAll should permit any host")
	}
}

func TestDenyWins(t *testing.T) {
	// AllowAll then carve out one host with a deny.
	p := net.Compile(
		[]*net.AllowPolicy{net.AllowAll()},
		[]*net.DenyPolicy{net.Deny("blocked.example.com")},
	)
	if !p.AllowsHost("ok.example.com") {
		t.Error("non-denied host should be allowed by AllowAll")
	}
	if p.AllowsHost("blocked.example.com") {
		t.Error("deny should override AllowAll")
	}
	// Deny a whole subtree while allowing the rest.
	p2 := net.Compile(
		[]*net.AllowPolicy{net.Allow("*.example.com")},
		[]*net.DenyPolicy{net.Deny("*.internal.example.com")},
	)
	if !p2.AllowsHost("api.example.com") {
		t.Error("api should be allowed")
	}
	if p2.AllowsHost("db.internal.example.com") {
		t.Error("internal subtree should be denied")
	}
	// A method-scoped deny does not block the host outright (the host stays
	// reachable for other methods); enforcement happens at the HTTP layer.
	p3 := net.Compile(
		[]*net.AllowPolicy{net.AllowAll()},
		[]*net.DenyPolicy{net.Deny("api.example.com").Method("POST")},
	)
	if !p3.AllowsHost("api.example.com") {
		t.Error("method-scoped deny should not block the host at the host level")
	}
}

func TestAllowsSocketHost(t *testing.T) {
	// Host-only deny blocks the raw-socket host.
	p := net.Compile([]*net.AllowPolicy{net.AllowAll()}, []*net.DenyPolicy{net.Deny("blocked.example.com")})
	if p.AllowsSocketHost("blocked.example.com") {
		t.Error("host deny should block the raw-socket host")
	}
	if !p.AllowsSocketHost("ok.example.com") {
		t.Error("a non-denied host should be reachable")
	}
	// A port-scoped deny blocks the whole host on the raw-socket path (fail closed):
	// the dial callback cannot see the port, so the deny cannot be applied precisely.
	pp := net.Compile([]*net.AllowPolicy{net.AllowAll()}, []*net.DenyPolicy{net.Deny("internal.corp").Port(22)})
	if pp.AllowsSocketHost("internal.corp") {
		t.Error("port-scoped deny must block the raw-socket host (fail closed)")
	}
	// A purely method-scoped deny is HTTP-specific and does not apply to a raw socket.
	pm := net.Compile([]*net.AllowPolicy{net.AllowAll()}, []*net.DenyPolicy{net.Deny("api.example.com").Method("POST")})
	if !pm.AllowsSocketHost("api.example.com") {
		t.Error("a method-only deny should not block a raw socket")
	}
	// No allow rule → not reachable; nil is safe.
	if net.Compile(nil, nil).AllowsSocketHost("x") {
		t.Error("empty policy should deny")
	}
	var nilp *net.Access
	if nilp.AllowsSocketHost("x") {
		t.Error("nil Access should deny")
	}
}

func TestCheckSocketDial(t *testing.T) {
	ctx := context.Background()
	// Multi-rule policy with DIFFERENT ports: because the dial hook now supplies
	// the resolved host, host+port are matched jointly per rule, so one host
	// cannot be reached on the other host's port (the old cross-rule union leak).
	a := net.Compile([]*net.AllowPolicy{
		net.Allow("a.corp").Port(443).AllowPrivateIP(),
		net.Allow("b.corp").Port(9090).AllowPrivateIP(),
	}, nil)
	for _, tc := range []struct {
		host, ip string
		port     int
		ok       bool
	}{
		{"a.corp", "10.0.0.5", 443, true},
		{"a.corp", "10.0.0.5", 9090, false}, // b.corp's port must NOT leak to a.corp
		{"b.corp", "10.0.0.6", 443, false},  // a.corp's port must NOT leak to b.corp
		{"b.corp", "10.0.0.6", 9090, true},
		{"evil.corp", "10.0.0.9", 443, false}, // unlisted host
	} {
		err := a.CheckSocketDial(ctx, "tcp", tc.host, tc.ip, tc.port)
		if (err == nil) != tc.ok {
			t.Errorf("CheckSocketDial(%s@%s:%d) err=%v, want ok=%v", tc.host, tc.ip, tc.port, err, tc.ok)
		}
	}
	// A private IP under a rule that did not opt into AllowPrivateIP is refused.
	pub := net.Compile([]*net.AllowPolicy{net.Allow("pub.example").Port(443)}, nil)
	if err := pub.CheckSocketDial(ctx, "tcp", "pub.example", "10.0.0.1", 443); err == nil {
		t.Error("private IP without AllowPrivateIP must be refused")
	}
	// A literal-IP dial (no resolved host) falls back to the host-less union check.
	if err := a.CheckSocketDial(ctx, "tcp", "", "10.0.0.5", 443); err != nil {
		t.Errorf("literal-IP dial on an allowed port should pass: %v", err)
	}
}

func TestCheckDialPrivateIPIntersection(t *testing.T) {
	loop := netip.MustParseAddr("127.0.0.1")
	// Every allow rule permits private → loopback allowed on the raw-socket path.
	all := net.Compile([]*net.AllowPolicy{
		net.Allow("a").Port(80).AllowPrivateIP(),
		net.Allow("b").Port(80).AllowPrivateIP(),
	}, nil)
	if err := all.CheckDial(context.Background(), "tcp", loop, 80); err != nil {
		t.Errorf("all-private policy should permit loopback: %v", err)
	}
	// A mixed policy (one rule lacks AllowPrivateIP) blocks private on the raw-socket
	// path — otherwise a public host rebinding to a private IP could reach it under
	// another host's grant.
	mixed := net.Compile([]*net.AllowPolicy{
		net.Allow("a").Port(80).AllowPrivateIP(),
		net.Allow("b").Port(80),
	}, nil)
	if err := mixed.CheckDial(context.Background(), "tcp", loop, 80); err == nil {
		t.Error("mixed policy should block private IPs on the raw-socket path")
	}
}

func TestCheckDialSSRFNormalization(t *testing.T) {
	// Enabled policy, private addresses not permitted, port 80 allowed.
	a := net.Compile([]*net.AllowPolicy{net.Allow("anything").Port(80)}, nil)

	// Every loopback/unspecified/link-local/private form must be blocked,
	// including IPv4-mapped-IPv6 spellings that some netip predicates do not see
	// through (e.g. ::ffff:0.0.0.0).
	blocked := []string{
		"127.0.0.1", "::1", "0.0.0.0", "::",
		"169.254.169.254", "10.0.0.1", "192.168.1.1", "172.16.0.1",
		"::ffff:127.0.0.1", "::ffff:0.0.0.0", "::ffff:169.254.169.254", "::ffff:10.0.0.1",
		"fc00::1", "fe80::1", // ULA, link-local
		"224.0.0.1", "239.0.0.1", "ff02::1", // multicast
		"255.255.255.255",        // limited broadcast
		"100.64.0.1",             // CGNAT (RFC 6598)
		"192.0.0.1",              // IETF protocol assignments
		"64:ff9b::7f00:1",        // NAT64 embedding 127.0.0.1
		"2002:7f00:1::1",         // 6to4 embedding 127.0.0.1
		"2001:0000:4136:e378::1", // Teredo
		"0.0.0.1", "0.1.2.3",     // 0.0.0.0/8 "this host"
		"::127.0.0.1", "::10.0.0.1", // deprecated IPv4-compatible embeds
		"64:ff9b::7f00:1%eth0", // zoned NAT64 must not bypass the prefix check
		"2002:7f00:1::1%eth0",  // zoned 6to4
	}
	for _, s := range blocked {
		ip := netip.MustParseAddr(s)
		err := a.CheckDial(context.Background(), "tcp", ip, 80)
		if err == nil {
			t.Errorf("CheckDial(%s) should be blocked by the SSRF guard", s)
			continue
		}
		// The error must not disclose the resolved IP (internal-topology leak).
		if strings.Contains(err.Error(), s) {
			t.Errorf("CheckDial(%s) error leaked the resolved IP: %v", s, err)
		}
	}

	// A genuinely public address on an allowed port is permitted.
	if err := a.CheckDial(context.Background(), "tcp", netip.MustParseAddr("93.184.216.34"), 80); err != nil {
		t.Errorf("public address should be allowed: %v", err)
	}
	// ...and its mapped form too, once normalized.
	if err := a.CheckDial(context.Background(), "tcp", netip.MustParseAddr("::ffff:93.184.216.34"), 80); err != nil {
		t.Errorf("mapped public address should be allowed: %v", err)
	}
}

func TestFlagsAndGates(t *testing.T) {
	// AllowPrivateIP lets a loopback address through CheckDial; the custom Dial
	// gate is consulted and can veto.
	called := false
	gate := func(_ context.Context, _ string, _ netip.Addr, _ int) error {
		called = true
		return nil
	}
	a := net.Compile([]*net.AllowPolicy{
		net.Allow("h").Port(443).AllowPrivateIP().MaxResponseBytes(1024).Dial(gate),
	}, nil)
	if err := a.CheckDial(context.Background(), "tcp", netip.MustParseAddr("127.0.0.1"), 443); err != nil {
		t.Errorf("AllowPrivateIP should permit loopback: %v", err)
	}
	if !called {
		t.Error("custom dial gate was not invoked")
	}

	// A vetoing gate blocks the dial.
	vetoed := net.Compile([]*net.AllowPolicy{
		net.Allow("h").Port(443).AllowPrivateIP().
			Dial(func(_ context.Context, _ string, _ netip.Addr, _ int) error { return errGate }),
	}, nil)
	if err := vetoed.CheckDial(context.Background(), "tcp", netip.MustParseAddr("127.0.0.1"), 443); err == nil {
		t.Error("dial gate veto should block the connection")
	}
}
