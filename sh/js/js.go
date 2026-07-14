// Package js provides the js command, backed by
// github.com/goccy/go-spidermonkey (a wasm SpiderMonkey). It lives in its own
// package so that heavy dependency (the embedded engine) is only compiled and
// linked into binaries that reference js.JS.
//
// The engine is sandboxed by construction: SpiderMonkey exposes no file,
// network, or subprocess API to a script, the WASI layer denies all filesystem
// access, the host environment is not leaked, and memory can be hard-capped via
// the wasm linear-memory limit. A script communicates only through stdin and
// through print()/console.log output.
package js

import (
	"fmt"
	"io"
	"strings"

	sm "github.com/goccy/go-spidermonkey"

	"github.com/goccy/sheena/sh"
)

type jsCmd struct{}

func (jsCmd) Name() string { return "js" }

// newInterpreter is indirected through a variable so tests can inject the
// construction failures the real constructor produces only under bad configs.
var newInterpreter = sm.NewInterpreter

// Run executes JavaScript from -e, a script file (read from the sandbox
// filesystem), or standard input, in a sandboxed wasm SpiderMonkey engine.
func (jsCmd) Run(ec *sh.ExecContext) error {
	source, usedStdin, ok := readSource(ec)
	if !ok {
		return sh.Exit(2)
	}

	cfg := sm.Config{Env: []string{}}
	// The sandbox's memory cap sizes the wasm linear-memory backstop; the GC
	// heap must stay at or below a quarter of it so an out-of-memory surfaces as
	// a catchable JS error rather than aborting the instance.
	if mem := int(ec.MaxMemoryBytes); mem > 0 {
		cfg.MaxMemoryBytes = mem
		cfg.MaxHeapBytes = mem / 4
	}
	if !usedStdin {
		cfg.Stdin = ec.Stdin
	}

	interp, err := newInterpreter(cfg)
	if err != nil {
		return ec.Fail(1, "js: %v\n", err)
	}
	defer func() { _ = interp.Close() }()

	res, evalErr := evalWithInterrupt(ec, interp, source)
	if evalErr != nil {
		return ec.Fail(1, "js: %v\n", evalErr)
	}

	_, _ = io.WriteString(ec.Stdout, res.Stdout)
	stderr := res.Stderr
	if !res.Ok && stderr == "" {
		stderr = res.Error // fall back to the exception string if nothing was captured
	}
	_, _ = io.WriteString(ec.Stderr, stderr)

	if !res.Ok {
		return sh.Exit(1)
	}
	return nil
}

// evalWithInterrupt runs the program, firing an interrupt if the context is
// canceled (which is how the sandbox's timeout stops a runaway script).
func evalWithInterrupt(ec *sh.ExecContext, interp *sm.Interpreter, source string) (sm.EvalResult, error) {
	interrupter, ierr := interp.PrepareInterrupt()
	done := make(chan struct{})
	if ierr == nil {
		go func() {
			select {
			case <-ec.Ctx.Done():
				interrupter.Fire()
			case <-done:
			}
		}()
	}
	// close(done) even on panic, so the interrupter goroutine cannot leak.
	defer close(done)

	var res sm.EvalResult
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
		res, err = interp.Eval(source)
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
