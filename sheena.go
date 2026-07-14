// Package sheena provides a lightweight, in-process sandbox for safely executing
// the tool calls an AI agent requests, on the same host as the agent.
//
// A Sandbox exposes a bash tool whose commands run against an isolated in-memory
// filesystem with no access to the host. Its Tools/CallTool API is SDK-neutral,
// so it plugs into any Go AI SDK without an adapter.
package sheena

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/net"
	"github.com/goccy/sheena/sh"
)

// bashInputSchema is the JSON Schema for the built-in bash tool's input.
const bashInputSchema = `{"type":"object","properties":` +
	`{"command":{"type":"string","description":"The bash command to execute."}},` +
	`"required":["command"]}`

// Sandbox is a configured sandbox instance. It holds the virtual filesystem,
// which persists across successive tool calls, and is safe for concurrent use.
type Sandbox struct {
	policy Policy
	fs     fs.FS
	net    *net.Access
	reg    *sh.Registry
	engine *sh.Engine
}

// New creates a Sandbox from a Policy. Only the commands listed in
// policy.Command.Allow are registered, so the sandbox can run nothing the policy
// did not explicitly permit.
func New(policy Policy) (*Sandbox, error) {
	fsys := policy.FS
	if fsys == nil {
		fsys = fs.Nop()
	}
	reg := sh.NewRegistry()
	reg.Register(policy.Command.Allow...)

	dir := policy.Command.WorkDir
	if dir == "" {
		dir = "/"
	}
	netAccess := policy.Network.compile()
	engine := sh.New(sh.Config{
		FS:                fsys,
		Reg:               reg,
		WorkDir:           dir,
		Env:               policy.Command.Env,
		MaxCommandCount:   policy.Limits.MaxCommandCount,
		MaxMemoryBytes:    policy.Limits.MaxMemoryBytes,
		MaxRecursionDepth: policy.Limits.MaxRecursionDepth,
		Network:           netAccess,
	})

	return &Sandbox{policy: policy, fs: fsys, net: netAccess, reg: reg, engine: engine}, nil
}

// FS returns the sandbox's virtual filesystem.
func (s *Sandbox) FS() fs.FS { return s.fs }

// ExecBash runs a bash command in the sandbox and returns its result.
func (s *Sandbox) ExecBash(ctx context.Context, command string) (Result, error) {
	if s.policy.Limits.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.policy.Limits.Timeout)
		defer cancel()
	}
	var stdout, stderr bytes.Buffer
	// Always route both streams through one mutex-guarded writer. mvdan/sh runs
	// pipeline stages and background jobs (`echo a & echo b &`) in concurrent
	// goroutines that share these writers, so unsynchronized writes to the raw
	// bytes.Buffers would race even when no output cap is configured. A zero max
	// means "synchronize but do not cap".
	budget := &outputCap{max: s.policy.Limits.MaxOutputBytes}
	out := &limitedWriter{w: &stdout, budget: budget}
	errw := &limitedWriter{w: &stderr, budget: budget}

	// Run in a goroutine and race it against the deadline. mvdan/sh's interpreter
	// and the wasm interpreters honor ctx, but a pure-Go builtin that ignores it
	// (e.g. a huge sort/seq) would otherwise run past the deadline and block the
	// call. The watchdog bounds the CALL's latency to the timeout; a builtin that
	// ignores cancellation keeps running in its (now detached) goroutine, but the
	// caller is no longer held hostage. A non-nil empty stdin avoids a nil-reader
	// panic in commands that read stdin (cat/head/tail/tee).
	type outcome struct {
		code sh.ExitCode
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		// Contain any panic (e.g. a malformed script that trips a bug in the
		// interpreter) as a failed Result rather than crashing the host process.
		// The recovered value is carried out as the call's error.
		defer func() {
			if r := recover(); r != nil {
				// Preserve the recovered value's error kind when it is one so the
				// caller can inspect it with errors.As/Is; otherwise carry it as text.
				var err error
				if perr, ok := r.(error); ok {
					err = fmt.Errorf("recovered from panic: %w", perr)
				} else {
					err = fmt.Errorf("recovered from panic: %v", r)
				}
				done <- outcome{1, err}
			}
		}()
		code, err := s.engine.Run(ctx, command, bytes.NewReader(nil), out, errw)
		done <- outcome{code, err}
	}()

	select {
	case o := <-done:
		// Read the buffers under the output lock: interp does not wait for
		// background jobs (`cmd &`), so an unwaited job may still be writing
		// through the mutex-guarded limitedWriter after Run returns.
		budget.mu.Lock()
		res := Result{
			Stdout:   stdout.String(),
			Stderr:   stderr.String(),
			ExitCode: int(o.code),
			IsError:  o.err != nil || o.code != 0,
		}
		limited := budget.limited
		budget.mu.Unlock()
		// Hitting an enforced limit is not a Go-level failure: report it on the
		// result rather than as an error. interp may swallow the write error from
		// a truncated builtin, so the output cap is detected via the shared flag.
		if errors.Is(o.err, sh.ErrCommandLimit) || limited {
			res.IsError = true
			if res.ExitCode == 0 {
				res.ExitCode = 1
			}
			return res, nil
		}
		return res, o.err
	case <-ctx.Done():
		// The deadline fired (or the caller canceled). Read whatever was produced
		// under the output lock, since the command's goroutine may still be
		// writing to the same buffers.
		budget.mu.Lock()
		res := Result{
			Stdout:   stdout.String(),
			Stderr:   stderr.String(),
			ExitCode: exitTimeout,
			IsError:  true,
		}
		budget.mu.Unlock()
		return res, nil
	}
}

// exitTimeout is the exit code reported when a call exceeds its deadline
// (matching GNU timeout's convention).
const exitTimeout = 124

// outputCap is the shared budget for a call's combined stdout+stderr. It also
// serializes writes: pipeline stages and background jobs write concurrently, so
// every write goes through mu. A max of zero means "serialize only, no cap".
type outputCap struct {
	mu      sync.Mutex
	written int64
	max     int64
	limited bool
}

var errOutputLimit = errors.New("output limit exceeded")

// limitedWriter serializes writes across the streams sharing an outputCap and,
// when the cap is set (max > 0), caps their combined size: once the budget is
// exhausted it writes what it can and reports errOutputLimit while recording
// that the limit was reached.
type limitedWriter struct {
	w      io.Writer
	budget *outputCap
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	l.budget.mu.Lock()
	defer l.budget.mu.Unlock()
	if l.budget.max <= 0 { // serialize only, uncapped
		n, err := l.w.Write(p)
		l.budget.written += int64(n)
		return n, err
	}
	remaining := l.budget.max - l.budget.written
	if remaining <= 0 {
		l.budget.limited = true
		return 0, errOutputLimit
	}
	if int64(len(p)) > remaining {
		n, _ := l.w.Write(p[:remaining])
		l.budget.written += int64(n)
		l.budget.limited = true
		return n, errOutputLimit
	}
	n, err := l.w.Write(p)
	l.budget.written += int64(n)
	return n, err
}

// Tools returns the tool definitions this sandbox exposes.
func (s *Sandbox) Tools() []Tool {
	desc := "Execute a bash command in a sandboxed shell with an isolated in-memory filesystem. " +
		"Available commands: " + strings.Join(s.reg.Names(), ", ") + "."
	return []Tool{{
		Name:        "bash",
		Description: desc,
		InputSchema: json.RawMessage(bashInputSchema),
	}}
}

// CallTool dispatches a tool call by name with JSON input.
func (s *Sandbox) CallTool(ctx context.Context, name string, input json.RawMessage) (Result, error) {
	switch name {
	case "bash":
		var in struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(input, &in); err != nil {
			return Result{}, fmt.Errorf("bash: invalid input: %w", err)
		}
		return s.ExecBash(ctx, in.Command)
	default:
		return Result{}, fmt.Errorf("unknown tool: %q", name)
	}
}
