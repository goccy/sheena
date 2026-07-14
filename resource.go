package sheena

import (
	"context"
	stdnet "net"
	"net/http"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/net"
)

// Resource is the bundle of policy-bound handles a user-defined tool should use
// instead of the host os/net. A tool that reads files through Resource.FS,
// makes requests through Resource.HTTPClient (or dials through Resource.Dialer),
// and honors Resource.Context automatically runs under the sandbox's filesystem
// confinement, network policy, and timeout — no Sheena-specific wrapper types
// are forced on the tool's own logic.
//
// The handles are the sandbox's shared instances and remain usable for the
// process lifetime; Sheena does not revoke them when a call returns. A tool must
// therefore not stash a handle and use it after its call (or from a goroutine
// that outlives the call): such use bypasses the per-call timeout and output cap,
// and a goroutine the tool spawns runs unconfined and uncancelled. The FS and
// network confinement still apply to the handle itself, but the per-call limits
// do not. (A custom tool is trusted Go code; see the security model in README.)
type Resource struct {
	sb *Sandbox
}

// Resources returns the sandbox's policy-bound resource bundle. Hand it to a
// user tool's callback (or pull the handles inside an SDK tool-call handler) so
// the same restrictions apply to code Sheena did not write.
func (s *Sandbox) Resources() *Resource { return &Resource{sb: s} }

// FS returns the sandbox filesystem (path-confined, byte-accounted). It is the
// same filesystem bash commands see, so files persist across uses.
func (r *Resource) FS() fs.FS { return r.sb.fs }

// access returns the compiled network policy (deny-all when none was
// configured).
func (r *Resource) access() *net.Access { return r.sb.net }

// HTTPClient returns an *http.Client that enforces the network policy: host and
// method allowlists, private-address (SSRF) guard, redirect blocking, header
// injection, and the response-body cap. When network access is disabled it
// denies every request.
func (r *Resource) HTTPClient() *http.Client { return r.access().HTTPClient() }

// Dialer returns a *net.Dialer whose Control hook enforces the socket-level
// policy (private-address guard, port allowlist, custom gate). When network
// access is disabled it denies every connection.
func (r *Resource) Dialer() *stdnet.Dialer { return r.access().Dialer() }

// Context derives a context that carries the sandbox's timeout. The caller must
// call the returned cancel function when done, per context conventions.
func (r *Resource) Context(parent context.Context) (context.Context, context.CancelFunc) {
	if r.sb.policy.Limits.Timeout > 0 {
		return context.WithTimeout(parent, r.sb.policy.Limits.Timeout)
	}
	return context.WithCancel(parent)
}
