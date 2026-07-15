// Package net describes the network access a sandbox is allowed. Access is
// deny-by-default: it permits nothing until it is compiled from allow rules
// (AllowPolicy) and optional deny rules (DenyPolicy). A deny always wins over an
// allow, and if nothing matches the request is denied. The actual dialing and
// HTTP enforcement built from an Access live in client.go. The HTTP path enforces
// port and method scoping precisely; the raw-socket path (AllowsSocketHost /
// CheckDial) is coarser because its dial callback has no host.
package net

import (
	"context"
	"maps"
	"net/netip"
	"slices"
	"strings"
)

// AllowPolicy is an immutable allow rule. It permits access to one host pattern,
// optionally narrowed by port and HTTP method (the matching predicate), and
// carries the effects applied to a permitted request: injected headers, a
// response-body cap, cross-host redirect policy, the private-address override,
// and a custom dial gate. To permit several hosts, list several rules. Every
// chained method returns a new AllowPolicy, so a base rule can be reused to
// derive several without aliasing.
//
// Host patterns are matched case-insensitively; a trailing dot is ignored:
//   - "example.com"    exact host
//   - "*.example.com"  any subdomain, any depth, but not the apex
//   - "example.*"      a single trailing label ("example.org", not "example.a.b")
//   - "*"              any host (prefer AllowAll)
type AllowPolicy struct {
	host             string
	ports            []int
	methods          []string
	headers          map[string]string
	allowPrivateIP   bool
	blockRedirects   bool
	maxResponseBytes int64
	dial             func(ctx context.Context, network string, ip netip.Addr, port int) error
}

// DenyPolicy is an immutable deny rule. It blocks access to one host pattern
// (same syntax as AllowPolicy), optionally narrowed by port and HTTP method. A
// request matched by any DenyPolicy is refused regardless of the allow rules —
// deny always wins. (A method restriction is HTTP-specific: on the raw-socket
// path, which has no method, a method-only deny does not apply.) Blocking has
// nothing to configure, so a DenyPolicy carries none of AllowPolicy's effects:
// it exposes only Port and Method.
type DenyPolicy struct {
	host    string
	ports   []int
	methods []string
}

// Allow returns an allow rule for a single host pattern. Cross-host redirects
// are blocked by default. To permit several hosts, list several rules.
func Allow(host string) *AllowPolicy {
	return &AllowPolicy{host: host, blockRedirects: true}
}

// AllowAll returns an allow rule that matches any host.
func AllowAll() *AllowPolicy {
	return &AllowPolicy{host: "*", blockRedirects: true}
}

// Deny returns a deny rule for a single host pattern.
func Deny(host string) *DenyPolicy {
	return &DenyPolicy{host: host}
}

// clone returns a deep copy so the chained methods never mutate a shared base.
func (a *AllowPolicy) clone() *AllowPolicy {
	c := *a
	c.ports = slices.Clone(a.ports)
	c.methods = slices.Clone(a.methods)
	if a.headers != nil {
		c.headers = maps.Clone(a.headers)
	}
	return &c
}

// Port restricts connections to the given ports (default: any).
func (a *AllowPolicy) Port(ports ...int) *AllowPolicy {
	c := a.clone()
	c.ports = append(c.ports, ports...)
	return c
}

// Method restricts HTTP methods (default: GET and HEAD).
func (a *AllowPolicy) Method(methods ...string) *AllowPolicy {
	c := a.clone()
	c.methods = append(c.methods, methods...)
	return c
}

// Header injects an outbound header (e.g. an auth token) at the request
// boundary, so secrets never appear in command arguments.
func (a *AllowPolicy) Header(key, val string) *AllowPolicy {
	c := a.clone()
	if c.headers == nil {
		c.headers = map[string]string{}
	}
	c.headers[key] = val
	return c
}

// AllowPrivateIP permits connections to loopback/link-local/private addresses,
// which are rejected by default (SSRF guard).
func (a *AllowPolicy) AllowPrivateIP() *AllowPolicy {
	c := a.clone()
	c.allowPrivateIP = true
	return c
}

// BlockRedirects controls whether cross-host redirects are refused (default true).
func (a *AllowPolicy) BlockRedirects(block bool) *AllowPolicy {
	c := a.clone()
	c.blockRedirects = block
	return c
}

// MaxResponseBytes caps the size of a response body.
func (a *AllowPolicy) MaxResponseBytes(n int64) *AllowPolicy {
	c := a.clone()
	c.maxResponseBytes = n
	return c
}

// Dial installs a low-level connection gate, evaluated with the resolved IP so
// it can defeat DNS rebinding.
func (a *AllowPolicy) Dial(fn func(ctx context.Context, network string, ip netip.Addr, port int) error) *AllowPolicy {
	c := a.clone()
	c.dial = fn
	return c
}

// Port restricts the deny to the given ports (default: any port).
func (d *DenyPolicy) Port(ports ...int) *DenyPolicy {
	c := *d
	c.ports = append(slices.Clone(d.ports), ports...)
	c.methods = slices.Clone(d.methods)
	return &c
}

// Method restricts the deny to the given HTTP methods (default: any method).
func (d *DenyPolicy) Method(methods ...string) *DenyPolicy {
	c := *d
	c.ports = slices.Clone(d.ports)
	c.methods = append(slices.Clone(d.methods), methods...)
	return &c
}

// matchHost reports whether host matches pattern. Both are normalized
// (lower-cased, trailing dot stripped) before comparison.
func matchHost(pattern, host string) bool {
	pattern = normalizeHost(pattern)
	host = normalizeHost(host)
	switch {
	case pattern == "*":
		return true
	case strings.HasPrefix(pattern, "*."):
		// Subdomains at any depth, but not the apex: "*.example.com" matches
		// "a.example.com" and "a.b.example.com", not "example.com".
		return strings.HasSuffix(host, pattern[1:]) && len(host) > len(pattern)-1
	case strings.HasSuffix(pattern, ".*"):
		// A single trailing label: "example.*" matches "example.org", not
		// "example.a.b" and not "example." (an empty label).
		rest, ok := strings.CutPrefix(host, pattern[:len(pattern)-1])
		return ok && rest != "" && !strings.Contains(rest, ".")
	default:
		return pattern == host
	}
}

func normalizeHost(h string) string {
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

func matchPort(ports []int, port int) bool {
	return len(ports) == 0 || slices.Contains(ports, port)
}

func matchMethod(methods []string, method string) bool {
	for _, m := range methods {
		if strings.EqualFold(m, method) {
			return true
		}
	}
	return false
}

// matchesHost reports whether the allow rule's host pattern matches host.
func (a *AllowPolicy) matchesHost(host string) bool { return matchHost(a.host, host) }

// allowsMethod reports whether method is permitted. With no Method set, only the
// safe read methods GET and HEAD are allowed.
func (a *AllowPolicy) allowsMethod(method string) bool {
	if len(a.methods) == 0 {
		return method == "GET" || method == "HEAD"
	}
	return matchMethod(a.methods, method)
}

// hostPortMatch reports whether the rule matches (host, port), ignoring method —
// the socket-layer predicate.
func (a *AllowPolicy) hostPortMatch(host string, port int) bool {
	return a.matchesHost(host) && matchPort(a.ports, port)
}

// fullMatch reports whether the rule matches (host, port, method) — the
// authoritative HTTP-layer predicate.
func (a *AllowPolicy) fullMatch(host string, port int, method string) bool {
	return a.hostPortMatch(host, port) && a.allowsMethod(method)
}

// methodScoped reports whether the deny is narrowed to specific methods (and so
// cannot be evaluated at the socket layer, where the method is unknown).
func (d *DenyPolicy) methodScoped() bool { return len(d.methods) > 0 }

func (d *DenyPolicy) matchesHost(host string) bool { return matchHost(d.host, host) }

// hostPortMatch reports whether the deny matches (host, port), ignoring method.
func (d *DenyPolicy) hostPortMatch(host string, port int) bool {
	return d.matchesHost(host) && matchPort(d.ports, port)
}

// fullMatch reports whether the deny matches (host, port, method). With no
// Method set, the deny applies to every method.
func (d *DenyPolicy) fullMatch(host string, port int, method string) bool {
	if !d.hostPortMatch(host, port) {
		return false
	}
	return len(d.methods) == 0 || matchMethod(d.methods, method)
}
