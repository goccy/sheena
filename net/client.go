package net

import (
	"context"
	"errors"
	"fmt"
	"io"
	stdnet "net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"syscall"
)

// ErrHostNotAllowed and friends are returned by the enforcing transport/dialer.
var (
	ErrHostNotAllowed   = errors.New("host not allowed by network policy")
	ErrMethodNotAllowed = errors.New("method not allowed by network policy")
	ErrPortNotAllowed   = errors.New("port not allowed by network policy")
	ErrPrivateAddress   = errors.New("connection to private address blocked")
	ErrRedirectBlocked  = errors.New("cross-host redirect blocked")
)

// Access is a compiled network policy: a set of allow rules plus deny rules,
// with deny winning. It is what every network-backed command receives
// (ExecContext.Net) and the single place host/port/method/redirect/SSRF
// enforcement lives. The zero value (and a nil *Access) denies all access.
type Access struct {
	allow []*AllowPolicy
	deny  []*DenyPolicy
}

// Compile builds an Access from allow and deny rules. The slices are cloned so
// later mutation by the caller cannot affect the policy.
func Compile(allow []*AllowPolicy, deny []*DenyPolicy) *Access {
	return &Access{allow: slices.Clone(allow), deny: slices.Clone(deny)}
}

// Enabled reports whether any host could be permitted (there is at least one
// allow rule). A nil Access, or one with no allow rules, denies everything.
func (a *Access) Enabled() bool { return a != nil && len(a.allow) > 0 }

// requestRule returns the allow rule governing (host, port, method), or nil if
// the request is denied by a deny rule or matched by no allow rule. This is the
// authoritative HTTP-layer decision.
func (a *Access) requestRule(host string, port int, method string) *AllowPolicy {
	if a == nil {
		return nil
	}
	for _, d := range a.deny {
		if d.fullMatch(host, port, method) {
			return nil
		}
	}
	for _, r := range a.allow {
		if r.fullMatch(host, port, method) {
			return r
		}
	}
	return nil
}

// dialRule returns an allow rule permitting a socket connection to (host, port),
// or nil if denied or unmatched. It is method-agnostic: a method-scoped deny is
// deferred to the HTTP layer (the method is unknown at connect time), and an
// allow rule matches on host+port regardless of its method restriction.
func (a *Access) dialRule(host string, port int) *AllowPolicy {
	if a == nil {
		return nil
	}
	for _, d := range a.deny {
		if !d.methodScoped() && d.hostPortMatch(host, port) {
			return nil
		}
	}
	for _, r := range a.allow {
		if r.hostPortMatch(host, port) {
			return r
		}
	}
	return nil
}

// denyReason returns the most specific error explaining why (host, port, method)
// is refused: a disallowed host, then a disallowed port (or port/host deny), then
// a disallowed method. It is only called once a rule lookup has already failed.
func (a *Access) denyReason(host string, port int, method string) error {
	if !a.AllowsHost(host) {
		return fmt.Errorf("%w: %s", ErrHostNotAllowed, host)
	}
	if a.dialRule(host, port) == nil {
		return fmt.Errorf("%w: %d", ErrPortNotAllowed, port)
	}
	return fmt.Errorf("%w: %s", ErrMethodNotAllowed, method)
}

// AllowsHost reports whether host could be reached at all: some allow rule
// matches it and no unconditional (port- and method-agnostic) deny blocks it.
// It is the coarse host-level check used to attribute a refusal on the HTTP path
// (host vs. port vs. method); the precise decision is made by requestRule and
// dialRule. The raw-socket path uses the stricter AllowsSocketHost instead.
func (a *Access) AllowsHost(host string) bool {
	if a == nil {
		return false
	}
	for _, d := range a.deny {
		if !d.methodScoped() && len(d.ports) == 0 && d.matchesHost(host) {
			return false
		}
	}
	for _, r := range a.allow {
		if r.matchesHost(host) {
			return true
		}
	}
	return false
}

// allAllowPrivateIP reports whether every allow rule permits private addresses.
// The raw-socket path (python's outbound-connection callback) sees only the
// resolved IP and port, never the host, so it cannot bind AllowPrivateIP to a
// specific rule; it therefore honors it only when the whole policy opts in.
// Otherwise a public host that rebinds to a private IP could reach it under a
// different host's private-IP grant. The HTTP path enforces AllowPrivateIP per
// rule (see AllowPolicy.checkDial) and is unaffected.
func (a *Access) allAllowPrivateIP() bool {
	for _, r := range a.allow {
		if !r.allowPrivateIP {
			return false
		}
	}
	return len(a.allow) > 0
}

func (a *Access) anyAllowsPort(port int) bool {
	for _, r := range a.allow {
		if matchPort(r.ports, port) {
			return true
		}
	}
	return false
}

// AllowsSocketHost reports whether host may be reached over a raw socket (the
// python/js path, gated at DNS-resolve time). Like AllowsHost it requires an
// allow rule to match, but it additionally refuses a host matched by any deny
// that is not purely method-scoped: the raw-socket dial callback cannot see the
// port, so a port-scoped deny is enforced conservatively at the host level (fail
// closed). A purely method-scoped deny is HTTP-specific and does not apply to a
// raw socket, which carries no HTTP method.
//
// Port scoping is enforced at connect time by [Access.CheckSocketDial], which
// (given the resolved host) matches host+port jointly per rule, so this
// host-level gate only needs to admit a host that some allow rule matches.
func (a *Access) AllowsSocketHost(host string) bool {
	if a == nil {
		return false
	}
	for _, d := range a.deny {
		// Block unless the deny is purely method-scoped (HTTP-specific).
		if d.matchesHost(host) && (!d.methodScoped() || len(d.ports) != 0) {
			return false
		}
	}
	for _, r := range a.allow {
		if r.matchesHost(host) {
			return true
		}
	}
	return false
}

// CheckDial applies the socket-level guards to a resolved address without a
// host: the private-address (SSRF) guard, the port allow-list, and any custom
// dial gates. The dial callback sees only the IP and port, so port is the union
// of the allow rules and the private-address override requires every rule to opt
// in (see allAllowPrivateIP); the per-host allow/deny decision is made separately
// via AllowsSocketHost at resolve time. Returns nil if the connection is
// permitted.
func (a *Access) CheckDial(ctx context.Context, network string, ip netip.Addr, port int) error {
	if !a.Enabled() {
		return ErrHostNotAllowed
	}
	// Normalize before the private-address checks: unmap IPv4-in-IPv6
	// (e.g. ::ffff:0.0.0.0, which IsUnspecified does not see through) and strip
	// any IPv6 zone (netip.Prefix.Contains returns false for a zoned address, so
	// a zone would otherwise let a blocked-prefix address slip past the guard).
	ip = ip.Unmap().WithZone("")
	if isPrivate(ip) && !a.allAllowPrivateIP() {
		// Do not embed the resolved IP: with an empty host allowlist that would
		// disclose the internal DNS->IP mapping of a name the agent supplied.
		return ErrPrivateAddress
	}
	if !a.anyAllowsPort(port) {
		return fmt.Errorf("%w: %d", ErrPortNotAllowed, port)
	}
	for _, r := range a.allow {
		if r.dial != nil {
			if err := r.dial(ctx, network, ip, port); err != nil {
				return err
			}
		}
	}
	return nil
}

// CheckSocketDial authorizes a raw-socket connection (the python/js path) to
// (host, ip, port). Unlike CheckDial it is given the host the guest resolved to
// reach the IP, so it matches host+port JOINTLY per rule via dialRule — closing
// the cross-rule port union CheckDial falls back to — and applies that rule's
// SSRF/private-address and custom-dial guards to the concrete IP. A "" host is a
// literal-IP dial with no name to bind, so it falls back to the host-less union
// check. Returns nil if the connection is permitted.
func (a *Access) CheckSocketDial(ctx context.Context, network, host, ip string, port int) error {
	if !a.Enabled() {
		return ErrHostNotAllowed
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ErrHostNotAllowed
	}
	if host == "" {
		return a.CheckDial(ctx, network, addr, port)
	}
	r := a.dialRule(host, port)
	if r == nil {
		if !a.AllowsHost(host) {
			return fmt.Errorf("%w: %s", ErrHostNotAllowed, host)
		}
		return fmt.Errorf("%w: %d", ErrPortNotAllowed, port)
	}
	return r.checkDial(ctx, network, addr, port)
}

// checkDial applies a single allow rule's socket-level guards (private-address
// guard and its custom dial gate) to a resolved address. The port was already
// matched when the rule was selected by dialRule.
func (a *AllowPolicy) checkDial(ctx context.Context, network string, ip netip.Addr, port int) error {
	ip = ip.Unmap().WithZone("")
	if !a.allowPrivateIP && isPrivate(ip) {
		return ErrPrivateAddress
	}
	if a.dial != nil {
		return a.dial(ctx, network, ip, port)
	}
	return nil
}

// Dialer returns a *net.Dialer whose Control hook enforces the host-agnostic
// socket guards via CheckDial. Because Control runs after DNS resolution with
// the concrete IP, the checks apply to the actual address dialed, defeating DNS
// rebinding.
func (a *Access) Dialer() *stdnet.Dialer {
	return &stdnet.Dialer{
		Control: func(network, address string, _ syscall.RawConn) error {
			host, portStr, err := stdnet.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			port, _ := strconv.Atoi(portStr)
			return a.CheckDial(context.Background(), network, ip, port)
		},
	}
}

// ruleContextKey carries the allow rule that authorized a request from
// guardTransport.RoundTrip down to the dialer, so the socket-level guard runs
// under the same rule — never a method-agnostic re-pick that could apply a
// different same-host rule's private-address override.
type ruleContextKey struct{}

// HTTPClient returns an *http.Client that enforces the whole policy per host:
// the host allow/deny decision, method allow-list, secret header injection, the
// socket-level guards, cross-host redirect blocking, and the response-body cap.
func (a *Access) HTTPClient() *http.Client {
	base := &http.Transport{
		// Force a fresh dial per request. The SSRF/dial guard must run for every
		// request under the specific rule that authorized it; connection reuse
		// (keep-alive or h2 multiplexing) would let a request ride a connection
		// dialed under a different same-host rule, skipping its guard.
		DisableKeepAlives: true,
		ForceAttemptHTTP2: false,
		DialContext: func(ctx context.Context, network, address string) (stdnet.Conn, error) {
			// The authorizing rule was stashed by guardTransport.RoundTrip, which
			// always runs first; fail closed if it is somehow absent.
			rule, ok := ctx.Value(ruleContextKey{}).(*AllowPolicy)
			if !ok || rule == nil {
				return nil, ErrHostNotAllowed
			}
			// Resolve the private-address guard and custom dial gate against that
			// rule, at Control time with the concrete IP (defeating DNS rebinding).
			d := &stdnet.Dialer{
				Control: func(network, address string, _ syscall.RawConn) error {
					h, ps, err := stdnet.SplitHostPort(address)
					if err != nil {
						return err
					}
					ip, err := netip.ParseAddr(h)
					if err != nil {
						return err
					}
					p, _ := strconv.Atoi(ps)
					return rule.checkDial(ctx, network, ip, p)
				},
			}
			return d.DialContext(ctx, network, address)
		},
	}
	return &http.Client{
		Transport: &guardTransport{base: base, access: a},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// The redirect target must itself be permitted.
			host := req.URL.Hostname()
			if a.requestRule(host, portOf(req.URL), req.Method) == nil {
				return fmt.Errorf("%w: %s", ErrHostNotAllowed, host)
			}
			// blockRedirects is a property of the hop being redirected AWAY from
			// (the previous request), not the target — it is that rule that wanted
			// its redirects contained.
			prev := via[len(via)-1]
			src := a.requestRule(prev.URL.Hostname(), portOf(prev.URL), prev.Method)
			if src != nil && src.blockRedirects && req.URL.Host != prev.URL.Host {
				return ErrRedirectBlocked
			}
			return nil
		},
	}
}

type guardTransport struct {
	base   *http.Transport
	access *Access
}

func (t *guardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := req.URL.Hostname()
	port := portOf(req.URL)
	rule := t.access.requestRule(host, port, req.Method)
	if rule == nil {
		return nil, t.access.denyReason(host, port, req.Method)
	}
	for k, v := range rule.headers {
		req.Header.Set(k, v)
	}
	// Thread the authorizing rule to the dialer so the socket-level guard runs
	// under exactly this rule, not one re-selected without the method.
	ctx := context.WithValue(req.Context(), ruleContextKey{}, rule)
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	// Always bound the body. When no explicit cap is set, a hostile (but allowed)
	// endpoint could otherwise stream unbounded data into host memory — commands
	// like curl read the whole body with io.ReadAll.
	resp.Body = &cappedBody{r: io.LimitReader(resp.Body, rule.responseLimit()), c: resp.Body}
	return resp, nil
}

// portOf returns the port a request targets: the explicit URL port, or the
// scheme default (443 for https, 80 otherwise).
func portOf(u *url.URL) int {
	if p := u.Port(); p != "" {
		n, _ := strconv.Atoi(p)
		return n
	}
	if u.Scheme == "https" {
		return 443
	}
	return 80
}

// defaultMaxResponseBytes bounds an HTTP response body when the policy sets no
// explicit MaxResponseBytes: a generous backstop for a lightweight sandbox that
// prevents an unbounded response from exhausting host memory.
const defaultMaxResponseBytes = 256 << 20 // 256 MiB

// responseLimit is the effective body cap: the configured MaxResponseBytes when
// set, otherwise the backstop.
func (a *AllowPolicy) responseLimit() int64 {
	if a.maxResponseBytes > 0 {
		return a.maxResponseBytes
	}
	return defaultMaxResponseBytes
}

// cappedBody limits how many bytes can be read from a response body.
type cappedBody struct {
	r io.Reader
	c io.Closer
}

func (b *cappedBody) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b *cappedBody) Close() error               { return b.c.Close() }

// blockedPrefixes are address ranges that route to internal networks or embed
// private/loopback IPv4 but are not caught by IsGlobalUnicast/IsPrivate.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),      // "this host" — 0.0.0.x reaches local services
	netip.MustParsePrefix("100.64.0.0/10"),  // CGNAT (RFC 6598) — internal in many clouds
	netip.MustParsePrefix("192.0.0.0/24"),   // IETF protocol assignments
	netip.MustParsePrefix("::/96"),          // deprecated IPv4-compatible ::x.x.x.x embeds
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64 (RFC 6052) — maps to arbitrary IPv4
	netip.MustParsePrefix("64:ff9b:1::/48"), // NAT64 local-use (RFC 8215)
	netip.MustParsePrefix("2002::/16"),      // 6to4 — embeds an IPv4 address
	netip.MustParsePrefix("2001::/32"),      // Teredo — embeds an IPv4 address
}

// isPrivate reports whether ip must not be dialed by the SSRF guard. It fails
// closed: only globally-routable unicast is permitted. IsGlobalUnicast already
// rejects loopback, link-local (unicast and multicast), general multicast, the
// unspecified address, and the IPv4 broadcast; private space and a handful of
// transition/CGNAT ranges that IsGlobalUnicast still accepts are excluded here.
func isPrivate(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
