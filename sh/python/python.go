// Package python provides the python3 command, backed by
// github.com/goccy/go-python (a wasm CPython). It lives in its own package so
// that heavy dependency (the embedded interpreter) is only compiled and linked
// into binaries that reference python.Python.
//
// The interpreter is fully sandboxed: it runs against an in-memory filesystem
// (never the host), its network is gated by the sandbox policy, its environment
// carries only sandbox defaults, and MaxMemoryBytes hard-caps the wasm
// linear-memory the interpreter allocates. Note that files the guest writes live
// in a host-side in-memory filesystem that MaxMemoryBytes does NOT bound (only
// the sandbox FS limits, enforced when results are copied back, and the timeout
// apply there) — a script that writes a very large file can still grow host
// memory during the run.
package python

import (
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"

	pyt "github.com/goccy/go-python"

	"github.com/goccy/sheena/sh"
)

type pyCmd struct{}

func (pyCmd) Name() string { return "python3" }

// Factory functions, indirected through variables so tests can inject the rare
// construction failures that the real (infallible-by-embed) constructors do not
// produce.
var (
	newStdlibMemFS = pyt.NewStdlibMemFS
	newInterpreter = pyt.NewInterpreter
)

// Run executes Python source from -c, a script file (read from the sandbox
// filesystem), or standard input.
func (pyCmd) Run(ec *sh.ExecContext) error {
	source, usedStdin, ok := readSource(ec)
	if !ok {
		return sh.Exit(2)
	}

	stdfs, err := newStdlibMemFS()
	if err != nil {
		return ec.Fail(1, "python3: %v\n", err)
	}
	stdlib, err := snapshotFiles(stdfs)
	if err != nil {
		return ec.Fail(1, "python3: %v\n", err)
	}
	if err = copySheenaToBase(ec.FS, stdfs); err != nil {
		return ec.Fail(1, "python3: %v\n", err)
	}

	cfg := pyt.Config{
		FS:             stdfs,
		Env:            []string{},
		MaxMemoryBytes: int(ec.MaxMemoryBytes),
		// Deny every subprocess spawn: a spawn runs a HOST binary (the wasm
		// CPython's posix_spawn escapes the sandbox FS/net policy entirely), so
		// os.popen / subprocess.Popen must not reach the host. go-python permits
		// all spawns when this is nil, so an explicit deny is mandatory.
		Exec: func(string, []string) bool { return false },
	}
	if !usedStdin {
		cfg.Stdin = ec.Stdin
	}
	applyNetPolicy(ec, &cfg)

	interp, err := newInterpreter(cfg)
	if err != nil {
		return ec.Fail(1, "python3: %v\n", err)
	}
	defer func() { _ = interp.Close() }()

	res, evalErr := evalWithInterrupt(ec, interp, source)
	if evalErr != nil {
		return ec.Fail(1, "python3: %v\n", evalErr)
	}

	_, _ = io.WriteString(ec.Stdout, res.Stdout)
	stderr := res.Stderr
	if stderr == "" {
		stderr = res.Error // fall back to the error string if no traceback was captured
	}
	_, _ = io.WriteString(ec.Stderr, stderr)

	// Persist the guest's file changes back to the sandbox. A failure here (e.g.
	// a write that the sandbox FS refuses or that exceeds MaxTotalBytes) must not
	// be swallowed: the script would otherwise report success for a file that was
	// never persisted.
	if cerr := copyBaseToSheena(stdfs, ec.FS, stdlib); cerr != nil {
		return ec.Fail(1, "python3: writing results: %v\n", cerr)
	}
	if !res.Ok {
		return sh.Exit(1)
	}
	return nil
}

// interruptRetryInterval is how often the watchdog re-raises KeyboardInterrupt
// after the context is canceled, until Eval returns. A single Fire can be lost:
// if the context is already canceled when the interpreter starts (a very short
// timeout, or slow setup on a loaded/instrumented host consuming the whole
// budget), the eval-breaker bit is set before Eval installs its thread state and
// is cleared during startup — so the loop would run unbounded. Re-firing closes
// that window without depending on when cancellation lands relative to Eval.
const interruptRetryInterval = 50 * time.Millisecond

// evalWithInterrupt runs the program, firing a KeyboardInterrupt if the context
// is canceled (which is how the sandbox's timeout stops a runaway script).
func evalWithInterrupt(ec *sh.ExecContext, interp *pyt.Interpreter, source string) (pyt.EvalResult, error) {
	// If the deadline is already blown before the interpreter even starts, do not
	// run the program at all — otherwise a lost first interrupt (see below) could
	// let a runaway script execute past a timeout that has already expired.
	if err := ec.Ctx.Err(); err != nil {
		return pyt.EvalResult{}, err
	}

	interrupter, ierr := interp.PrepareInterrupt()
	done := make(chan struct{})
	if ierr == nil {
		go func() {
			select {
			case <-ec.Ctx.Done():
			case <-done:
				return
			}
			// Cancellation landed: raise KeyboardInterrupt and keep re-raising
			// until Eval returns, so a single lost delivery cannot leave the
			// interpreter running unbounded.
			interrupter.Fire()
			t := time.NewTicker(interruptRetryInterval)
			defer t.Stop()
			for {
				select {
				case <-t.C:
					interrupter.Fire()
				case <-done:
					return
				}
			}
		}()
	}
	// close(done) even on panic, so the interrupter goroutine cannot leak.
	defer close(done)

	var res pyt.EvalResult
	var err error
	// The interpreter runs in this process; a panic from the wasm host layer on
	// adversarial input would otherwise crash the whole agent. Contain it as a
	// normal evaluation failure (non-zero exit) instead.
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("interpreter panic: %v", r)
			}
		}()
		res, err = interp.Eval(source)
	}()
	return res, err
}

// applyNetPolicy wires the sandbox network policy into the interpreter's dial,
// resolve and socket gates. When the policy denies network access, every gate
// denies.
func applyNetPolicy(ec *sh.ExecContext, cfg *pyt.Config) {
	if ec.Net == nil || !ec.Net.Enabled() {
		cfg.Dial = func(_, _ string, _ int) bool { return false }
		cfg.Resolve = func(_ string) bool { return false }
		cfg.NetAccess = func(_ string) bool { return false }
		return
	}
	access := ec.Net
	cfg.Resolve = func(host string) bool { return access.AllowsSocketHost(host) }
	cfg.Dial = func(network, ipStr string, port int) bool {
		ip, err := netip.ParseAddr(ipStr)
		if err != nil {
			return false
		}
		return access.CheckDial(ec.Ctx, network, ip, port) == nil
	}
	cfg.NetAccess = func(_ string) bool { return true }
}

// readSource resolves the program text and reports (source, whether stdin was
// consumed, whether parsing succeeded).
func readSource(ec *sh.ExecContext) (string, bool, bool) {
	args := ec.Args[1:]
	for i := range args {
		if args[i] == "-c" {
			if i+1 < len(args) {
				return args[i+1], false, true
			}
			ec.Errorf("python3: argument expected for the -c option\n")
			return "", false, false
		}
	}
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			data, err := ec.FS.ReadFile(ec.Resolve(a))
			if err != nil {
				ec.Errorf("python3: can't open file '%s': %v\n", a, err)
				return "", false, false
			}
			return string(data), false, true
		}
	}
	data, err := ec.ReadStdin()
	if err != nil {
		ec.Errorf("python3: %v\n", err)
		return "", false, false
	}
	return string(data), true, true
}

// Python runs Python source in a sandboxed wasm CPython interpreter.
var Python sh.Command = pyCmd{}
