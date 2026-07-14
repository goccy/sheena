package js

import (
	"context"
	"errors"
	"strings"
	"testing"

	sm "github.com/goccy/go-spidermonkey"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
)

// failReader is a stdin that always errors, to exercise the read-failure path.
type failReader struct{}

func (failReader) Read([]byte) (int, error) { return 0, errors.New("stdin boom") }

func execJS(ec *sh.ExecContext) (string, int) {
	var errb strings.Builder
	ec.Stderr = &errb
	err := jsCmd{}.Run(ec)
	code := 0
	var ee *sh.ExitError
	if errors.As(err, &ee) {
		code = ee.Code
	} else if err != nil {
		code = 1
	}
	return errb.String(), code
}

func TestConstructionFailure(t *testing.T) {
	orig := newInterpreter
	t.Cleanup(func() { newInterpreter = orig })
	newInterpreter = func(sm.Config) (*sm.Interpreter, error) {
		return nil, errors.New("init failed")
	}

	ec := &sh.ExecContext{
		Ctx:    context.Background(),
		Args:   []string{"js", "-e", "1+1"},
		Dir:    "/",
		Stdout: &strings.Builder{},
		FS:     fs.Mem(),
	}
	errOut, code := execJS(ec)
	if code != 1 || !strings.Contains(errOut, "init failed") {
		t.Errorf("construction failure: code=%d err=%q", code, errOut)
	}
}

func TestStdinReadError(t *testing.T) {
	ec := &sh.ExecContext{
		Ctx:    context.Background(),
		Args:   []string{"js"}, // no -e, no file -> reads stdin
		Dir:    "/",
		Stdin:  failReader{},
		Stdout: &strings.Builder{},
		FS:     fs.Mem(),
	}
	errOut, code := execJS(ec)
	if code != 2 || !strings.Contains(errOut, "js:") {
		t.Errorf("stdin error: code=%d err=%q", code, errOut)
	}
}
