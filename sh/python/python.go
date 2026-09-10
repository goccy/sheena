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
	"errors"
	"fmt"
	"io"
	"strings"

	pyt "github.com/goccy/go-python"
	gopythonfs "github.com/goccy/go-python/fs"

	"github.com/goccy/sheena/sh"
)

type pyCmd struct{}

func (pyCmd) Name() string { return "python3" }

// Factory functions, indirected through variables so tests can inject the rare
// construction failures that the real (infallible-by-embed) constructors do not
// produce.
var (
	newStdlibMemFS = gopythonfs.NewStdlibMemFS
	newInterpreter = pyt.New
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
		// os.popen / subprocess.Popen must not reach the host. go-python already
		// denies when this is nil; the explicit deny documents the intent.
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

	res, evalErr := evalSource(ec, interp, source)
	if evalErr != nil {
		return ec.Fail(1, "python3: %v\n", evalErr)
	}

	// sys.exit(n) is a clean exit with that status, like the real python3: it is
	// not an exception to report.
	exitCode, exited := 0, false
	if res.Error != nil {
		exitCode, exited = pyt.ExitCode(res.Error)
	}

	_, _ = io.WriteString(ec.Stdout, res.Stdout)
	stderr := res.Stderr
	if stderr == "" && res.Error != nil && !exited {
		// No traceback was captured on stderr: report the exception ourselves.
		var perr *pyt.PythonError
		if errors.As(res.Error, &perr) && perr.Traceback != "" {
			stderr = perr.Traceback
		} else {
			stderr = res.Error.Error() + "\n"
		}
	}
	_, _ = io.WriteString(ec.Stderr, stderr)

	// Persist the guest's file changes back to the sandbox. A failure here (e.g.
	// a write that the sandbox FS refuses or that exceeds MaxTotalBytes) must not
	// be swallowed: the script would otherwise report success for a file that was
	// never persisted.
	if cerr := copyBaseToSheena(stdfs, ec.FS, stdlib); cerr != nil {
		return ec.Fail(1, "python3: writing results: %v\n", cerr)
	}
	switch {
	case res.Error == nil:
		return nil
	case !exited:
		return sh.Exit(1)
	case exitCode == 0:
		return nil
	default:
		return sh.Exit(exitCode)
	}
}

// evalSource runs the program. Cancellation of ec.Ctx (the sandbox's timeout)
// raises KeyboardInterrupt inside the interpreter and surfaces as a Go error.
func evalSource(ec *sh.ExecContext, interp *pyt.Python, source string) (pyt.Result, error) {
	// If the deadline is already blown before the interpreter even starts, do not
	// run the program at all.
	if err := ec.Ctx.Err(); err != nil {
		return pyt.Result{}, err
	}
	var res pyt.Result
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
		res, err = interp.Eval(ec.Ctx, source)
	}()
	return res, err
}

// applyNetPolicy wires the sandbox network policy into the interpreter's dial,
// resolve and socket gates. When the policy denies network access, every gate
// denies.
func applyNetPolicy(ec *sh.ExecContext, cfg *pyt.Config) {
	if ec.Net == nil || !ec.Net.Enabled() {
		cfg.Dial = func(_, _, _ string, _ int) bool { return false }
		cfg.Resolve = func(_ string) bool { return false }
		return
	}
	access := ec.Net
	cfg.Resolve = func(host string) bool { return access.AllowsSocketHost(host) }
	// The dial hook receives the host the guest resolved for this IP, so port
	// scoping is enforced jointly with the host (per rule) rather than against the
	// union of all rules' ports.
	cfg.Dial = func(network, host, ipStr string, port int) bool {
		return access.CheckSocketDial(ec.Ctx, network, host, ipStr, port) == nil
	}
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
