package python

import (
	"context"
	"strings"
	"testing"

	pyt "github.com/goccy/go-python"
	gopythonfs "github.com/goccy/go-python/fs"

	sfs "github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
)

func TestRunConstructionErrors(t *testing.T) {
	newEC := func() *sh.ExecContext {
		return &sh.ExecContext{
			Ctx: context.Background(), Args: []string{"python3", "-c", "print(1)"},
			Dir: "/", Stdin: strings.NewReader(""),
			Stdout: &strings.Builder{}, Stderr: &strings.Builder{}, FS: sfs.Mem(),
		}
	}

	// Standard-library filesystem construction failure.
	origFS := newStdlibMemFS
	newStdlibMemFS = func() (*gopythonfs.MemFS, error) { return nil, errFail }
	if err := (pyCmd{}).Run(newEC()); err == nil {
		t.Error("expected stdlib-fs construction error")
	}
	newStdlibMemFS = origFS

	// Interpreter construction failure.
	origInterp := newInterpreter
	newInterpreter = func(pyt.Config) (*pyt.Python, error) { return nil, errFail }
	if err := (pyCmd{}).Run(newEC()); err == nil {
		t.Error("expected interpreter construction error")
	}
	newInterpreter = origInterp
}
