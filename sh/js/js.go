// Package js provides the js command, backed by
// github.com/goccy/go-spidermonkey (a wasm SpiderMonkey). It lives in its own
// package so that heavy dependency (the embedded engine) is only compiled and
// linked into binaries that reference js.JS.
//
// The engine is sandboxed by construction: a fresh SpiderMonkey exposes no
// file, network, or subprocess API to a script, and the Node-compatible
// surface installed here (console, process, require) is fail-closed — every
// network/subprocess hook is left unset and therefore denies, and no filesystem
// is attached, so a script communicates only through stdin and through
// print()/console output. The host environment is not leaked, and memory is
// hard-capped via the wasm linear-memory limit.
package js

import (
	"fmt"
	"io"
	"strings"

	sm "github.com/goccy/go-spidermonkey"
	"github.com/goccy/go-spidermonkey/compat/nodejs"

	"github.com/goccy/sheena/sh"
)

type jsCmd struct{}

func (jsCmd) Name() string { return "js" }

// newInterpreter is indirected through a variable so tests can inject the
// construction failures the real constructor produces only under bad configs.
var newInterpreter = sm.New

// Run executes JavaScript from -e, a script file (read from the sandbox
// filesystem), or standard input, in a sandboxed wasm SpiderMonkey engine.
func (jsCmd) Run(ec *sh.ExecContext) error {
	source, usedStdin, ok := readSource(ec)
	if !ok {
		return sh.Exit(2)
	}

	// console.log/console.error write straight to the command's streams. The
	// Dial/Resolve/Listen/Exec hooks are deliberately left nil (deny all) and no
	// FS is attached, so the Node surface cannot reach the network, spawn a
	// process, or see a filesystem.
	cfg := sm.Config{Env: []string{}, Stdout: ec.Stdout, Stderr: ec.Stderr}
	// The sandbox's memory cap sizes the wasm linear-memory backstop.
	if mem := int(ec.MaxMemoryBytes); mem > 0 {
		cfg.MaxMemoryBytes = mem
	}
	if !usedStdin {
		cfg.Stdin = ec.Stdin
	}

	interp, err := newInterpreter(cfg)
	if err != nil {
		return ec.Fail(1, "js: %v\n", err)
	}
	defer func() { _ = interp.Close() }()

	rt, err := nodejs.Install(interp)
	if err != nil {
		return ec.Fail(1, "js: %v\n", err)
	}
	defer func() { _ = rt.Close() }()
	if err := interp.Global().DefineFunc("print", printTo(ec.Stdout)); err != nil {
		return ec.Fail(1, "js: %v\n", err)
	}

	res, evalErr := evalSource(ec, rt, source)
	if evalErr != nil {
		return ec.Fail(1, "js: %v\n", evalErr)
	}
	if rt.Exited() {
		// process.exit(n) is a clean exit with that status.
		if code := rt.ExitCode(); code != 0 {
			return sh.Exit(code)
		}
		return nil
	}
	if res.Error != nil {
		_, _ = fmt.Fprintln(ec.Stderr, res.Error.Error())
		return sh.Exit(1)
	}
	return nil
}

// printTo returns the classic shell print(): arguments joined by a space,
// followed by a newline, written to w.
func printTo(w io.Writer) sm.Func {
	return func(_ sm.Config, args []sm.Value) (sm.Value, error) {
		parts := make([]string, len(args))
		for i, a := range args {
			parts[i] = a.String()
		}
		_, err := io.WriteString(w, strings.Join(parts, " ")+"\n")
		return sm.Undefined(), err
	}
}

// evalSource runs the program to completion (event loop included).
// Cancellation of ec.Ctx (the sandbox's timeout) interrupts a runaway script
// and surfaces as a Go error.
func evalSource(ec *sh.ExecContext, rt *nodejs.Runtime, source string) (sm.Result, error) {
	if err := ec.Ctx.Err(); err != nil {
		return sm.Result{}, err
	}
	var res sm.Result
	var err error
	// The engine runs in this process; a panic from the wasm host layer on
	// adversarial input would otherwise crash the whole agent. Contain it as a
	// normal evaluation failure (non-zero exit) instead.
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("interpreter panic: %v", r)
			}
		}()
		res, err = rt.RunScript(ec.Ctx, source)
	}()
	return res, err
}

// readSource resolves the program text and reports (source, whether stdin was
// consumed, whether parsing succeeded).
func readSource(ec *sh.ExecContext) (string, bool, bool) {
	args := ec.Args[1:]
	for i := range args {
		if args[i] == "-e" {
			if i+1 < len(args) {
				return args[i+1], false, true
			}
			ec.Errorf("js: argument expected for the -e option\n")
			return "", false, false
		}
	}
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			data, err := ec.FS.ReadFile(ec.Resolve(a))
			if err != nil {
				ec.Errorf("js: can't open file '%s': %v\n", a, err)
				return "", false, false
			}
			return string(data), false, true
		}
	}
	data, err := ec.ReadStdin()
	if err != nil {
		ec.Errorf("js: %v\n", err)
		return "", false, false
	}
	return string(data), true, true
}

// JS runs JavaScript source in a sandboxed wasm SpiderMonkey engine.
var JS sh.Command = jsCmd{}
