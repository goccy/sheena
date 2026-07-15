package net

import (
	"net/url"
	"testing"
)

func TestPortOf(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want int
	}{
		{"http://h", 80},
		{"https://h", 443},
		{"http://h:8080", 8080},
		{"https://h:8443", 8443},
	} {
		u, _ := url.Parse(c.raw)
		if got := portOf(u); got != c.want {
			t.Errorf("portOf(%s) = %d, want %d", c.raw, got, c.want)
		}
	}
}

// TestAllowPolicyDerivationNoAlias asserts chained methods never mutate a shared
// base: two rules derived from one base must not leak each other's ports or
// methods.
func TestAllowPolicyDerivationNoAlias(t *testing.T) {
	base := Allow("h").Port(443)
	ro := base.Method("GET")
	rw := base.Method("POST")

	if !rw.allowsMethod("POST") {
		t.Error("rw should allow POST")
	}
	if ro.allowsMethod("POST") {
		t.Error("POST leaked into the read-only rule via a shared base")
	}
	if base.allowsMethod("POST") {
		t.Error("base rule was mutated by a derived method")
	}
	// With no Method set, only GET/HEAD are allowed.
	def := Allow("h")
	if !def.allowsMethod("GET") || !def.allowsMethod("HEAD") || def.allowsMethod("POST") {
		t.Error("default methods should be GET and HEAD only")
	}
	// Ports likewise are not shared-append aliased.
	p1 := base.Port(8080)
	p2 := base.Port(9090)
	if matchPort(p1.ports, 9090) || matchPort(p2.ports, 8080) {
		t.Error("port slices are aliased across derived rules")
	}
	// An empty port list means any port.
	if !matchPort(Allow("h").ports, 1234) {
		t.Error("empty port list should permit any port")
	}
}

func TestResponseLimitBackstop(t *testing.T) {
	// Unset -> backstop (never unbounded).
	if got := (&AllowPolicy{}).responseLimit(); got != defaultMaxResponseBytes {
		t.Errorf("default response limit = %d, want backstop %d", got, defaultMaxResponseBytes)
	}
	// Configured -> honored, even above the backstop (an explicit opt-in).
	if got := (&AllowPolicy{maxResponseBytes: 10}).responseLimit(); got != 10 {
		t.Errorf("configured limit = %d, want 10", got)
	}
	big := int64(defaultMaxResponseBytes) * 2
	if got := (&AllowPolicy{maxResponseBytes: big}).responseLimit(); got != big {
		t.Errorf("explicit large limit = %d, want %d", got, big)
	}
}
