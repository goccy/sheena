package sheena

import (
	"time"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/net"
	"github.com/goccy/sheena/sh"
)

// Policy configures a Sandbox. Its zero value is a safe default: no commands, an
// empty in-memory filesystem, no network, and no limits. Each field is one
// domain of the sandbox's behavior.
type Policy struct {
	// Command controls which commands may run and the environment they run in.
	Command CommandPolicy
	// FS is the sandbox filesystem. A nil FS means an empty in-memory filesystem
	// (fs.Nop) with no host access.
	FS fs.FS
	// Network is the network access policy. Its zero value denies all access.
	Network NetworkPolicy
	// Limits bounds execution.
	Limits Limits
}

// NetworkPolicy is the network access policy: a set of allow rules and deny
// rules. It is deny-by-default — the zero value permits nothing. For a request,
// a matching Deny rule always wins; otherwise the first matching Allow rule
// governs it (its port/method restriction and effects); if nothing matches, the
// request is denied.
//
// The HTTP-based commands (curl, htmlmd) enforce this fully per host, including
// port- and method-scoped rules. The raw-socket path used by the python
// interpreter is coarser — its dial callback sees only the resolved IP, never the
// host — so there a port-scoped (or unconditional) Deny blocks the whole host
// (fail closed), a purely method-scoped Deny is HTTP-specific and does not apply,
// the port allow-list is the union across allow rules, and AllowPrivateIP applies
// only when every allow rule opts in.
type NetworkPolicy struct {
	// Allow lists the permitted destinations, each a single-host rule built with
	// net.Allow(host) (or net.AllowAll) and refined with .Port/.Method/.Header/…
	Allow []*net.AllowPolicy
	// Deny lists destinations to block, each built with net.Deny(host) and
	// optionally narrowed with .Port/.Method. A deny always overrides an allow.
	Deny []*net.DenyPolicy
}

// compile builds the enforcing net.Access from the policy's rules.
func (p NetworkPolicy) compile() *net.Access { return net.Compile(p.Allow, p.Deny) }

// CommandPolicy selects the enabled commands and their execution environment.
type CommandPolicy struct {
	// Allow is the set of commands available inside the shell. It is empty by
	// default (nothing is allowed); reference the command values you want, e.g.
	// []sh.Command{sh.Cat, sh.Grep}. Unreferenced commands are removed from the
	// binary by dead-code elimination.
	Allow []sh.Command
	// Env provides the isolated environment; the host environment is not leaked
	// into the sandbox. Sandbox defaults are supplied for HOME/USER/UID/... so a
	// minimal policy does not expose the host's; set them here to override. (The
	// process id expansions $$/$PPID are the one exception — mvdan/sh reads the
	// real os.Getpid()/os.Getppid() directly and they cannot be masked.)
	Env map[string]string
	// WorkDir is the initial working directory. It defaults to "/".
	WorkDir string
}

// Limits bounds execution of a single tool call.
type Limits struct {
	// Timeout, if non-zero, bounds the wall-clock time of an ExecBash call: the
	// call returns by the deadline. Cancellation is cooperative — the shell and
	// the wasm interpreters honor it, and long-running built-ins poll it — but a
	// custom command that ignores its context keeps running in a detached
	// goroutine after the call returns (Go cannot forcibly stop a goroutine).
	Timeout time.Duration
	// MaxCommandCount, if non-zero, bounds how many commands a single call may
	// run (a guard against fork bombs and runaway loops).
	MaxCommandCount int
	// MaxOutputBytes, if non-zero, caps the combined output of a single call.
	MaxOutputBytes int64
	// MaxMemoryBytes, if non-zero, caps memory for interpreters that support a
	// hard limit: python and js via their wasm linear-memory caps, and the shell
	// via a per-expansion byte budget (so amplifying input cannot exhaust host
	// memory).
	MaxMemoryBytes int64
	// MaxRecursionDepth, if non-zero, bounds parser and interpreter recursion for
	// the shell, so deeply nested or self-recursive input cannot overflow the
	// goroutine stack (an uncatchable crash). A non-positive value selects a safe
	// default.
	MaxRecursionDepth int
}
