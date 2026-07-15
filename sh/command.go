package sh

// A Command is a program that runs inside the sandboxed shell (cat, grep, ...),
// implemented over an ExecContext that exposes only sandbox-scoped resources
// (the virtual filesystem, standard streams, the working directory and
// environment). There is one file per command.

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"strings"

	"github.com/goccy/sh/v3/expand"

	sfs "github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/net"
)

// ExecContext carries everything a command may touch. Commands must use these
// handles rather than the host os/net so the sandbox's confinement applies.
type ExecContext struct {
	Ctx    context.Context
	Args   []string // Args[0] is the command name
	Env    expand.Environ
	Dir    string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	FS     sfs.FS
	// Net is the network access policy. It is nil when the sandbox denies
	// network access; network-backed commands must check Net.Enabled().
	Net *net.Access
	// MaxMemoryBytes, if non-zero, is a memory cap for interpreters that
	// support one (currently python). Other commands ignore it.
	MaxMemoryBytes int64
}

// Resolve turns a possibly-relative path argument into a cleaned, rooted path
// inside the virtual filesystem.
func (ec *ExecContext) Resolve(name string) string { return sfs.Resolve(ec.Dir, name) }

// StdinReader returns ec.Stdin, or an empty reader when it is nil, so commands
// that stream from standard input never dereference a nil reader.
func (ec *ExecContext) StdinReader() io.Reader {
	if ec.Stdin == nil {
		return strings.NewReader("")
	}
	return ec.Stdin
}

// Errorf writes a formatted message to standard error.
func (ec *ExecContext) Errorf(format string, a ...any) {
	fmt.Fprintf(ec.Stderr, format, a...)
}

// Fail writes a formatted diagnostic to standard error and returns the exit
// error for code. It couples the "report then exit non-zero" idiom that command
// implementations repeat, so the message and the status cannot drift apart.
func (ec *ExecContext) Fail(code int, format string, a ...any) error {
	fmt.Fprintf(ec.Stderr, format, a...)
	return Exit(code)
}

// ReadStdin reads all of standard input. It is part of the toolkit that
// command implementations (including those in sub-packages) use to read input.
func (ec *ExecContext) ReadStdin() ([]byte, error) { return readAll(ec) }

// ReadInputs reads the named files (or standard input when names is empty) into
// a single buffer, resolving paths through the virtual filesystem. A "-" name
// reads standard input. It returns the data and an exit code that is 1 if any
// file could not be read (diagnostics prefixed with cmd are written to stderr).
func (ec *ExecContext) ReadInputs(cmd string, names []string) ([]byte, int) {
	return gatherInput(ec, cmd, names)
}

// Command is a single executable command.
type Command interface {
	Name() string
	Run(ec *ExecContext) error
}

// commandFunc adapts a plain function into a Command; construct it with
// NewCommandFunc.
type commandFunc struct {
	name string
	fn   func(ec *ExecContext) error
}

func (f commandFunc) Name() string              { return f.name }
func (f commandFunc) Run(ec *ExecContext) error { return f.fn(ec) }

// NewCommandFunc adapts a plain function into a Command with the given name,
// mirroring just-bash's defineCommand for simple user-defined tools. Taking the
// name and function as parameters makes both mandatory: unlike a struct literal,
// a caller cannot leave one unset and still compile.
func NewCommandFunc(name string, fn func(ec *ExecContext) error) Command {
	return commandFunc{name: name, fn: fn}
}

// ExitError carries a non-zero exit code out of a command's Run method.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

// Exit returns an error representing the given exit code, or nil for zero.
func Exit(code int) error {
	if code == 0 {
		return nil
	}
	return &ExitError{Code: code}
}

// errMsg renders err the way coreutils phrase common filesystem failures.
func errMsg(err error) string {
	switch {
	case errors.Is(err, iofs.ErrNotExist):
		return "No such file or directory"
	case errors.Is(err, iofs.ErrExist):
		return "File exists"
	}
	var pe *iofs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
