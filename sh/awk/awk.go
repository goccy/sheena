// Package awk provides the awk command, backed by github.com/benhoyt/goawk.
// It lives in its own package so that goawk is only compiled and linked into
// binaries that reference awk.Awk; sandboxes that do not use awk pull in none of
// it.
package awk

import (
	"bytes"
	"strings"

	"github.com/benhoyt/goawk/interp"
	"github.com/benhoyt/goawk/parser"

	"github.com/goccy/sheena/sh"
)

type awkCmd struct{}

// maxProgramBytes bounds the awk program text. goawk's recursive-descent parser
// recurses once per nested bracket with no depth limit, so the nesting depth (and
// thus the parse recursion) is at most the program length; 64 KiB is far beyond
// any real awk program yet keeps the goroutine-stack usage safe.
const maxProgramBytes = 1 << 16

func (awkCmd) Name() string { return "awk" }

// awkArgs holds the parsed awk options and operands.
type awkArgs struct {
	fieldSep, assign, progFile string
	hasFS, hasV, hasF          bool
	operands                   []string
}

// Run executes an AWK program via goawk with file and process access disabled
// and an empty environment, so the program is confined to stdin/stdout. Input
// files named as operands are read from the sandbox filesystem and fed as stdin.
func (awkCmd) Run(ec *sh.ExecContext) error {
	a, ok := parseAwkArgs(ec)
	if !ok {
		return sh.Exit(2)
	}

	var src string
	files := a.operands
	if a.hasF {
		data, err := ec.FS.ReadFile(ec.Resolve(a.progFile))
		if err != nil {
			return ec.Fail(2, "awk: %s: %v\n", a.progFile, err)
		}
		src = string(data)
	} else {
		if len(files) == 0 {
			return ec.Fail(2, "awk: no program text\n")
		}
		src, files = files[0], files[1:]
	}

	// goawk's recursive-descent parser recurses once per nested '(' / '{' with no
	// depth limit, so a deeply nested program overflows the goroutine stack — a
	// fatal runtime throw recover cannot catch. The nesting depth is at most the
	// program length, so bounding the program size bounds the recursion. 64 KiB is
	// far beyond any real awk program yet keeps the parse depth safe.
	if len(src) > maxProgramBytes {
		return ec.Fail(2, "awk: program too large (%d bytes; limit %d)\n", len(src), maxProgramBytes)
	}
	prog, err := parser.ParseProgram([]byte(src), nil)
	if err != nil {
		return ec.Fail(2, "awk: %v\n", err)
	}

	var vars []string
	if a.hasFS {
		vars = append(vars, "FS", a.fieldSep)
	}
	if a.hasV {
		if name, val, found := strings.Cut(a.assign, "="); found {
			vars = append(vars, name, val)
		}
	}

	input := ec.Stdin
	if len(files) > 0 {
		data, exit := ec.ReadInputs("awk", files)
		if exit != 0 {
			return sh.Exit(exit)
		}
		input = bytes.NewReader(data)
	}

	config := &interp.Config{
		Stdin:        input,
		Output:       ec.Stdout,
		Error:        ec.Stderr,
		Argv0:        "awk",
		Vars:         vars,
		NoExec:       true,
		NoFileWrites: true,
		NoFileReads:  true,
		Environ:      []string{},
	}
	// ExecuteContext (not ExecProgram) so the sandbox timeout / cancellation
	// applies: goawk checks the context periodically, so a runaway program like
	// BEGIN{while(1){}} is stopped instead of pinning a core forever.
	ip, err := interp.New(prog)
	if err != nil {
		return ec.Fail(2, "awk: %v\n", err)
	}
	status, err := ip.ExecuteContext(ec.Ctx, config)
	if err != nil {
		return ec.Fail(2, "awk: %v\n", err)
	}
	return sh.Exit(status)
}

// parseAwkArgs parses -F, -v and -f, returning the options and whether parsing
// succeeded.
func parseAwkArgs(ec *sh.ExecContext) (awkArgs, bool) {
	var a awkArgs
	args := ec.Args[1:]
	i := 0
loop:
	for i < len(args) {
		arg := args[i]
		switch {
		case arg == "--":
			i++
			break loop
		case strings.HasPrefix(arg, "-F"):
			a.hasFS = true
			a.fieldSep, i = flagValue(args, i, arg[2:])
		case strings.HasPrefix(arg, "-v"):
			a.hasV = true
			a.assign, i = flagValue(args, i, arg[2:])
		case strings.HasPrefix(arg, "-f"):
			a.hasF = true
			a.progFile, i = flagValue(args, i, arg[2:])
		case arg != "-" && strings.HasPrefix(arg, "-"):
			ec.Errorf("awk: invalid option %s\n", arg)
			return awkArgs{}, false
		default:
			break loop
		}
		i++
	}
	a.operands = args[i:]
	return a, true
}

// flagValue returns the value for a flag: the attached part (e.g. -F,) if
// present, otherwise the next argument, advancing the index accordingly.
func flagValue(args []string, i int, attached string) (string, int) {
	if attached != "" {
		return attached, i
	}
	if i+1 < len(args) {
		return args[i+1], i + 1
	}
	return "", i
}

// Awk runs an AWK program in the sandbox.
var Awk sh.Command = awkCmd{}
