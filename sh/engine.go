// Package sh is a sandboxed shell: it wires github.com/goccy/sh/v3's interpreter to
// Sheena's virtual filesystem and command registry, and provides the built-in
// commands that run inside it. Bash semantics (pipes, redirects, subshells,
// expansion, control flow, globbing) come from the interpreter; every external
// command is dispatched to the registry (never the host PATH) and every
// filesystem access goes through the virtual filesystem.
package sh

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"maps"
	"os"
	"strings"
	"sync/atomic"

	"github.com/goccy/sh/v3/expand"
	"github.com/goccy/sh/v3/interp"
	"github.com/goccy/sh/v3/syntax"

	sfs "github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/net"
)

// ExitCode is a shell exit status.
type ExitCode int

const (
	exitOK       ExitCode = 0   // success
	exitFailure  ExitCode = 1   // generic runtime failure
	exitUsage    ExitCode = 2   // parse or setup error
	exitNotFound ExitCode = 127 // command not found
	maxExitCode  ExitCode = 255 // widest value expressible as a shell status
)

// Engine executes bash commands against a fixed filesystem and command registry.
// It is safe for concurrent use: each Run builds its own interpreter.
type Engine struct {
	fs           sfs.FS
	reg          *Registry
	dir          string
	env          expand.Environ
	maxCommands  int
	maxMemory    int64
	maxRecursion int
	network      *net.Access
}

// Config configures an Engine.
type Config struct {
	FS      sfs.FS
	Reg     *Registry
	WorkDir string
	Env     map[string]string
	// MaxCommandCount, if non-zero, bounds how many commands a single Run may
	// execute (a guard against fork bombs and runaway loops).
	MaxCommandCount int
	// Network is the network access policy handed to commands.
	Network *net.Access
	// MaxMemoryBytes, if non-zero, bounds the bytes a single shell expansion may
	// produce, so amplifying input cannot exhaust host memory. A non-positive
	// value selects the interpreter's default.
	MaxMemoryBytes int64
	// MaxRecursionDepth, if non-zero, bounds parser and interpreter recursion, so
	// deeply nested or self-recursive input cannot overflow the goroutine stack. A
	// non-positive value selects the interpreter's default.
	MaxRecursionDepth int
}

// New creates an Engine.
func New(cfg Config) *Engine {
	dir := cfg.WorkDir
	if dir == "" {
		dir = "/"
	}
	// Seed sandbox defaults for the variables mvdan/sh would otherwise fill from
	// the host (os.UserHomeDir, os.Getuid, ...), so a minimal policy does not leak
	// the host home directory / user / uid through $HOME, $USER, $UID, etc. The
	// caller's Env overrides these. ($$/$PPID cannot be masked — interp reads the
	// real os.Getpid()/os.Getppid() directly.)
	env := map[string]string{
		"HOME": dir, "PWD": dir, "USER": "sandbox", "LOGNAME": "sandbox",
		"UID": "1000", "EUID": "1000", "GID": "1000",
	}
	maps.Copy(env, cfg.Env)
	// Force $TMPDIR to a non-directory so mvdan/sh's process-substitution FIFO
	// (created with a host mkfifo under $TMPDIR) fails before any host artifact or
	// goroutine is created. unsupportedShellFeature rejects proc-subst statically,
	// but that walk cannot see a script built at runtime (`eval 'cat <(cat)'`);
	// this is the backstop that keeps proc-subst off the host regardless. Set
	// after the caller's Env so it cannot be overridden to re-enable the escape.
	env["TMPDIR"] = os.DevNull
	pairs := make([]string, 0, len(env))
	for k, v := range env {
		pairs = append(pairs, k+"="+v)
	}
	return &Engine{
		fs:           cfg.FS,
		reg:          cfg.Reg,
		dir:          dir,
		env:          expand.ListEnviron(pairs...),
		maxCommands:  cfg.MaxCommandCount,
		maxMemory:    cfg.MaxMemoryBytes,
		maxRecursion: cfg.MaxRecursionDepth,
		network:      cfg.Network,
	}
}

// ErrCommandLimit is returned when a Run exceeds MaxCommandCount.
var ErrCommandLimit = errors.New("command count limit exceeded")

// Run parses and executes command, returning its exit code. A non-zero exit
// code is not an error; err is non-nil only for parse failures or unexpected
// runtime failures (for example a canceled context).
func (e *Engine) Run(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (ExitCode, error) {
	file, err := syntax.NewParser(syntax.RecursionLimit(e.maxRecursion)).Parse(strings.NewReader(command), "")
	if err != nil {
		return exitUsage, err
	}
	// Process substitution <(...) / >(...) is implemented by mvdan/sh with a real
	// host mkfifo opened directly (bypassing OpenHandler), which escapes the
	// virtual filesystem and leaks a host FIFO + a goroutine per use. Coproc is
	// similar. Reject scripts that use them.
	if feature := unsupportedShellFeature(file); feature != "" {
		fmt.Fprintf(stderr, "%s: not supported in the sandbox\n", feature)
		return exitUsage, nil
	}
	// Pipeline stages run concurrently, so the command counter is atomic.
	var count atomic.Int64
	runner, err := interp.New(
		interp.StdIO(stdin, stdout, stderr),
		interp.Env(e.env),
		// Bound expansion memory and interpreter recursion so guest input cannot
		// exhaust host memory or overflow the stack. A non-positive value selects
		// the interpreter's default.
		interp.MaxExpandBytes(e.maxMemory),
		interp.RecursionLimit(e.maxRecursion),
		interp.ExecHandlers(e.execMiddleware),
		interp.OpenHandler(e.openHandler),
		interp.StatHandler(e.statHandler),
		interp.ReadDirHandler2(e.readDirHandler),
		// CallHandler fires for every simple command — including interp's own
		// builtins — with the fully-expanded argv, before dispatch. It is the
		// only place that sees through quoting/escaping/eval, so it is where the
		// host-probing builtins (type / command -v) are refused: they resolve
		// names by stat-ing the host filesystem, bypassing the registry.
		interp.CallHandler(func(_ context.Context, args []string) ([]string, error) {
			if e.maxCommands > 0 && count.Add(1) > int64(e.maxCommands) {
				return nil, ErrCommandLimit
			}
			if name := hostProbeName(args); name != "" {
				fmt.Fprintf(stderr, "%s: not available in the sandbox\n", name)
				return nil, errHostProbe
			}
			return args, nil
		}),
	)
	if err != nil {
		return exitUsage, err
	}
	// interp.Dir validates against the host filesystem, so set the virtual
	// working directory directly instead of using the Dir option.
	runner.Dir = e.dir

	if err := runner.Run(ctx, file); err != nil {
		if errors.Is(err, errHostProbe) {
			return exitNotFound, nil // already reported to stderr
		}
		var status interp.ExitStatus
		if errors.As(err, &status) {
			return ExitCode(status), nil
		}
		return exitFailure, err
	}
	return exitOK, nil
}

// unsupportedShellFeature returns "process substitution" or "coproc" if the
// script uses either — both reach the host outside the FS handlers (a real host
// mkfifo / pipe) — or "" otherwise. Interpreter panics (an unimplemented
// construct, an empty-name function, a bad arithmetic form) no longer need a
// guard here: the goccy/sh fork recovers them at every interpreter goroutine
// boundary, and ExecBash recovers the foreground path, so an ill-formed or
// unsupported script fails gracefully instead of crashing the host.
func unsupportedShellFeature(file *syntax.File) string {
	var found string
	syntax.Walk(file, func(node syntax.Node) bool {
		if found != "" {
			return false
		}
		switch node.(type) {
		case *syntax.ProcSubst:
			found = "process substitution"
		case *syntax.CoprocClause:
			found = "coproc"
		}
		return found == ""
	})
	return found
}

// errHostProbe is returned by the CallHandler to abort a script that invokes a
// host-probing builtin; Run maps it to a clean "command not found" exit.
var errHostProbe = errors.New("host-probing builtin refused")

// hostProbeName inspects one fully-expanded command invocation and returns the
// offending builtin ("type" or "command -v/-V") if it would stat the host
// filesystem, or "" otherwise. It looks through leading `builtin`/`command`
// wrappers, since those re-dispatch the real builtin. `hash` is not included:
// interp's hash is a runtime no-op that touches nothing. The plain `command
// <cmd>` and `command -p <cmd>` execution forms are allowed — they route through
// the exec handler like any other command.
func hostProbeName(args []string) string {
	i := 0
	for i < len(args) && (args[i] == "builtin" || args[i] == "command") {
		if args[i] == "command" {
			for j := i + 1; j < len(args); j++ {
				if !strings.HasPrefix(args[j], "-") {
					break // an operand: the execution form
				}
				if strings.ContainsAny(args[j], "vV") {
					return "command " + args[j]
				}
			}
		}
		i++
	}
	if i < len(args) && args[i] == "type" {
		return "type"
	}
	return ""
}

// execMiddleware dispatches external commands to the tools registry. It never
// chains to the default handler, so commands not in the registry are reported
// as "command not found" rather than executed from the host PATH.
func (e *Engine) execMiddleware(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	_ = next
	return func(ctx context.Context, args []string) (rerr error) {
		hc := interp.HandlerCtx(ctx)
		if len(args) == 0 {
			return nil
		}
		cmd, ok := e.reg.Lookup(args[0])
		if !ok {
			fmt.Fprintf(hc.Stderr, "%s: command not found\n", args[0])
			return interp.ExitStatus(exitNotFound)
		}
		ec := &ExecContext{
			Ctx:    ctx,
			Args:   args,
			Env:    hc.Env,
			Dir:    hc.Dir,
			Stdin:  hc.Stdin,
			Stdout: hc.Stdout,
			Stderr: hc.Stderr,
			// Overlay the virtual device files so /dev/null, /dev/stdout and
			// /dev/stderr also work as command operands, not only as redirections.
			FS:             devFS{FS: e.fs, stdout: hc.Stdout, stderr: hc.Stderr},
			Net:            e.network,
			MaxMemoryBytes: e.maxMemory,
		}
		// Contain a panic in a command here, on whichever goroutine the
		// interpreter dispatched it (a background job `cmd &` or an earlier
		// pipeline stage runs on its own goroutine that the ExecBash worker's
		// recover cannot reach — an unrecovered panic there would crash the host).
		defer func() {
			if r := recover(); r != nil {
				// Preserve the recovered value's error kind when it is one (a
				// runtime.Error, an *ExitError, …) so callers can still inspect it
				// with errors.As/Is; otherwise carry it as text.
				if perr, ok := r.(error); ok {
					rerr = fmt.Errorf("%s: recovered from panic: %w", args[0], perr)
				} else {
					rerr = fmt.Errorf("%s: recovered from panic: %v", args[0], r)
				}
			}
		}()
		err := cmd.Run(ec)
		if err == nil {
			return nil
		}
		var ee *ExitError
		if errors.As(err, &ee) {
			code := ExitCode(ee.Code)
			if code < exitOK || code > maxExitCode {
				code = exitFailure
			}
			return interp.ExitStatus(code)
		}
		fmt.Fprintf(hc.Stderr, "%s: %v\n", args[0], err)
		return interp.ExitStatus(exitFailure)
	}
}

// openHandler routes redirection opens through the virtual filesystem. It must
// return a *fs.PathError on failure; any other error type is treated by interp
// as fatal and aborts the whole script.
func (e *Engine) openHandler(ctx context.Context, path string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
	hc := interp.HandlerCtx(ctx)
	resolved := sfs.Resolve(hc.Dir, path)
	// Virtualize the common special files so ubiquitous idioms like `2>/dev/null`
	// work; the virtual FS has no /dev, and these must not reach the host anyway.
	if dev, ok := openDev(resolved, hc.Stdout, hc.Stderr); ok {
		return dev, nil
	}
	f, err := e.fs.OpenFile(resolved, flag, perm)
	if err != nil {
		return nil, asPathError("open", path, err)
	}
	return f, nil
}

// statHandler is called by interp for cd, test and similar. interp resolves the
// path against its working directory before calling and does not attach a
// HandlerContext here, so we use the name as given (already rooted in the
// virtual namespace).
func (e *Engine) statHandler(_ context.Context, name string, _ bool) (iofs.FileInfo, error) {
	clean := sfs.Clean(name)
	// The virtual device files exist (as character devices) for test/[, ls, cd.
	if dev, ok := openDev(clean, nil, nil); ok {
		return dev.Stat()
	}
	info, err := e.fs.Stat(clean)
	if err != nil {
		return nil, asPathError("stat", name, err)
	}
	return info, nil
}

func (e *Engine) readDirHandler(ctx context.Context, path string) ([]iofs.DirEntry, error) {
	hc := interp.HandlerCtx(ctx)
	entries, err := e.fs.ReadDir(sfs.Resolve(hc.Dir, path))
	if err != nil {
		return nil, asPathError("readdir", path, err)
	}
	return entries, nil
}

func asPathError(op, path string, err error) error {
	var pe *iofs.PathError
	if errors.As(err, &pe) {
		return pe
	}
	return &iofs.PathError{Op: op, Path: path, Err: err}
}
