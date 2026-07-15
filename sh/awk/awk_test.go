package awk_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
	"github.com/goccy/sheena/sh/awk"
)

// TestAwkConfinement asserts the sandbox guards actually hold: awk cannot run a
// subprocess, read a host file, write a host file, or read the host environment.
func TestAwkConfinement(t *testing.T) {
	// system(): NoExec must make the pipe/exec fail rather than run a host command.
	if out, _, _ := run(seed(), "/", "", `BEGIN{ r = system("echo pwned"); print "rc", r }`); strings.Contains(out, "pwned") {
		t.Errorf("system() executed a host command: %q", out)
	}
	// getline < file: NoFileReads must block reading a host path.
	if out, _, _ := run(seed(), "/", "", `BEGIN{ while ((getline line < "/etc/hostname") > 0) print "READ", line }`); strings.Contains(out, "READ") {
		t.Errorf("getline read a host file: %q", out)
	}
	// print > file: NoFileWrites must block writing a host path.
	if _, _, code := run(seed(), "/", "", `BEGIN{ print "x" > "/tmp/sheena_awk_escape" }`); code == 0 {
		t.Error("print > file should be refused")
	}
	if _, err := os.Stat("/tmp/sheena_awk_escape"); !errors.Is(err, os.ErrNotExist) {
		_ = os.Remove("/tmp/sheena_awk_escape")
		t.Error("awk wrote a host file")
	}
	// ENVIRON must be empty (the host environment is not leaked).
	t.Setenv("SHEENA_AWK_SECRET", "leak")
	if out, _, _ := run(seed(), "/", "", `BEGIN{ print "ENV[" ENVIRON["SHEENA_AWK_SECRET"] "]" }`); !strings.Contains(out, "ENV[]") {
		t.Errorf("host environment leaked into awk: %q", out)
	}
}

// TestAwkContextTimeout: a runaway awk program is stopped by the context, so the
// sandbox timeout actually applies (previously ExecProgram ignored ec.Ctx).
func TestAwkContextTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var out, errb strings.Builder
	ec := &sh.ExecContext{
		Ctx:    ctx,
		Args:   []string{"awk", "BEGIN{while(1){}}"},
		Dir:    "/",
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errb,
		FS:     fs.Mem(),
	}
	done := make(chan struct{})
	go func() { _ = awk.Awk.Run(ec); close(done) }()
	select {
	case <-done: // context stopped the infinite loop
	case <-time.After(15 * time.Second):
		t.Fatal("awk ignored the context timeout (still running)")
	}
}

func run(fsys fs.FS, dir, stdin string, args ...string) (string, string, int) {
	var out, errb strings.Builder
	ec := &sh.ExecContext{
		Ctx:    context.Background(),
		Args:   append([]string{"awk"}, args...),
		Dir:    dir,
		Stdin:  strings.NewReader(stdin),
		Stdout: &out,
		Stderr: &errb,
		FS:     fsys,
	}
	err := awk.Awk.Run(ec)
	code := 0
	var ee *sh.ExitError
	if errors.As(err, &ee) {
		code = ee.Code
	} else if err != nil {
		code = 1
	}
	return out.String(), errb.String(), code
}

func seed() fs.FS {
	return fs.Mem().Seed(map[string]string{"/f": "1 alice\n2 bob\n", "/prog": "{print $2}"})
}

func TestAwkName(t *testing.T) {
	if awk.Awk.Name() != "awk" {
		t.Fatalf("name = %q", awk.Awk.Name())
	}
}

func TestAwkProgramTooLarge(t *testing.T) {
	// A deeply nested program would overflow goawk's recursive-descent parser (a
	// fatal stack overflow recover cannot catch); it must be rejected pre-parse.
	big := "BEGIN{print " + strings.Repeat("(", 100000) + "1" + strings.Repeat(")", 100000) + "}"
	if _, errb, code := run(seed(), "/", "", big); code == 0 || !strings.Contains(errb, "too large") {
		t.Errorf("oversized awk program: code=%d err=%q", code, errb)
	}
	// A normal program still runs.
	if out, _, code := run(seed(), "/", "", "BEGIN{print 6*7}"); code != 0 || strings.TrimSpace(out) != "42" {
		t.Errorf("normal awk: out=%q code=%d", out, code)
	}
}

func TestAwkProgramAndFlags(t *testing.T) {
	if out, _, _ := run(seed(), "/", "", "{print $2}", "f"); out != "alice\nbob\n" {
		t.Errorf("awk = %q", out)
	}
	if out, _, _ := run(seed(), "/", "a,b\n", "-F", ",", "{print $2}"); out != "b\n" {
		t.Errorf("awk -F = %q", out)
	}
	// Attached flag value form (-F,).
	if out, _, _ := run(seed(), "/", "a,b\n", "-F,", "{print $2}"); out != "b\n" {
		t.Errorf("awk -F, = %q", out)
	}
	if out, _, _ := run(seed(), "/", "x\n", "-v", "n=5", "{print n}"); out != "5\n" {
		t.Errorf("awk -v = %q", out)
	}
	if out, _, _ := run(seed(), "/", "", "-f", "prog", "f"); out != "alice\nbob\n" {
		t.Errorf("awk -f = %q", out)
	}
	if out, _, _ := run(seed(), "/", "", "{s+=$1} END{print s}", "f"); out != "3\n" {
		t.Errorf("awk END = %q", out)
	}
	// "--" terminator then program.
	if out, _, _ := run(seed(), "/", "hi\n", "--", "{print}"); out != "hi\n" {
		t.Errorf("awk -- = %q", out)
	}
}

func TestAwkErrors(t *testing.T) {
	if _, _, code := run(seed(), "/", ""); code != 2 {
		t.Error("awk no program")
	}
	if _, _, code := run(seed(), "/", "x\n", "{print("); code != 2 {
		t.Error("awk parse error")
	}
	if _, _, code := run(seed(), "/", "", "-f", "missing"); code != 2 {
		t.Error("awk missing progfile")
	}
	if _, _, code := run(seed(), "/", "", "-z"); code != 2 {
		t.Error("awk invalid option")
	}
	if _, _, code := run(seed(), "/", "in\n", "-f"); code == 0 {
		t.Error("awk -f without value should fail")
	}
}
