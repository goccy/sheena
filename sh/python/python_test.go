package python_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/net"
	"github.com/goccy/sheena/sh"
	"github.com/goccy/sheena/sh/python"
)

func run(fsys fs.FS, access *net.Access, mem int64, stdin string, args ...string) (string, string, int) {
	if fsys == nil {
		fsys = fs.Mem()
	}
	var out, errb strings.Builder
	ec := &sh.ExecContext{
		Ctx:            context.Background(),
		Args:           append([]string{"python3"}, args...),
		Dir:            "/",
		Stdin:          strings.NewReader(stdin),
		Stdout:         &out,
		Stderr:         &errb,
		FS:             fsys,
		Net:            access,
		MaxMemoryBytes: mem,
	}
	err := python.Python.Run(ec)
	code := 0
	var ee *sh.ExitError
	if errors.As(err, &ee) {
		code = ee.Code
	} else if err != nil {
		code = 1
	}
	return out.String(), errb.String(), code
}

func TestName(t *testing.T) {
	if python.Python.Name() != "python3" {
		t.Fatalf("name = %q", python.Python.Name())
	}
}

func TestSourceModes(t *testing.T) {
	fsys := fs.Mem().Seed(map[string]string{"/hello.py": "print('from file')"})
	if out, e, c := run(fsys, nil, 0, "", "-c", "print(6*7)"); c != 0 || strings.TrimSpace(out) != "42" {
		t.Errorf("-c: out=%q err=%q code=%d", out, e, c)
	}
	if out, _, c := run(fsys, nil, 0, "", "hello.py"); c != 0 || !strings.Contains(out, "from file") {
		t.Errorf("file: %q code=%d", out, c)
	}
	// A leading flag is skipped when locating the script operand.
	if out, _, c := run(fsys, nil, 0, "", "-u", "hello.py"); c != 0 || !strings.Contains(out, "from file") {
		t.Errorf("flag+file: %q code=%d", out, c)
	}
	if out, _, c := run(fsys, nil, 0, "print('from stdin')"); c != 0 || !strings.Contains(out, "from stdin") {
		t.Errorf("stdin: %q code=%d", out, c)
	}
}

func TestFileIO(t *testing.T) {
	fsys := fs.Mem().Seed(map[string]string{"/in.txt": "hello world\n"})
	code := "data=open('/in.txt').read().upper(); open('/out.txt','w').write(data)"
	if _, e, c := run(fsys, nil, 0, "", "-c", code); c != 0 {
		t.Fatalf("io run: err=%q code=%d", e, c)
	}
	if d, _ := fsys.ReadFile("/out.txt"); string(d) != "HELLO WORLD\n" {
		t.Errorf("copy-back = %q", d)
	}
}

func TestErrors(t *testing.T) {
	if _, _, c := run(nil, nil, 0, "", "-c", "raise ValueError('boom')"); c != 1 {
		t.Error("python error should exit 1")
	}
	if _, _, c := run(nil, nil, 0, "", "-c"); c != 2 {
		t.Error("-c without arg")
	}
	if _, _, c := run(nil, nil, 0, "", "missing.py"); c != 2 {
		t.Error("missing script file")
	}
}

func TestMemoryLimit(t *testing.T) {
	// A hard wasm memory cap turns a huge allocation into MemoryError.
	code := "b = bytearray(1 << 30)"
	if _, _, c := run(nil, nil, 128<<20, "", "-c", code); c != 1 {
		t.Errorf("memory cap should fail the allocation, code=%d", c)
	}
}

func TestTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	var out, errb strings.Builder
	ec := &sh.ExecContext{
		Ctx: ctx, Args: []string{"python3", "-c", "while True: pass"},
		Dir: "/", Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, FS: fs.Mem(),
	}
	done := make(chan struct{})
	go func() {
		_ = python.Python.Run(ec)
		close(done)
	}()
	select {
	case <-done: // the interrupt stopped the infinite loop
	case <-time.After(15 * time.Second):
		t.Fatal("timeout was not enforced (python still running)")
	}
}

// TestTimeoutAlreadyExpired: the deadline may already be blown before Eval even
// starts — a very short timeout, or setup consuming the whole budget on a loaded
// host. A single KeyboardInterrupt fired in that window can be lost (the bit is
// set before the interpreter installs its thread state, then cleared during
// startup), so the watchdog must re-fire until Eval returns and the run must not
// execute a runaway loop past a timeout that has already expired.
func TestTimeoutAlreadyExpired(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // canceled before Run starts
	var out, errb strings.Builder
	ec := &sh.ExecContext{
		Ctx: ctx, Args: []string{"python3", "-c", "while True: pass"},
		Dir: "/", Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, FS: fs.Mem(),
	}
	done := make(chan struct{})
	go func() {
		_ = python.Python.Run(ec)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("already-expired deadline did not stop the loop (interrupt lost)")
	}
}

func TestRefuseDoesNotBreakPython(t *testing.T) {
	// A Refuse rule must not make python3 unusable: the refused file is kept out
	// of the guest, but an unrelated script runs normally.
	fsys := fs.Mem().Seed(map[string]string{"/secret": "x", "/ok.txt": "hi"}).Refuse("secret")
	out, _, c := run(fsys, nil, 0, "",
		"-c", "import os; print('has_secret', os.path.exists('/secret')); print(open('/ok.txt').read())")
	if c != 0 {
		t.Fatalf("Refuse should not break python3, code=%d", c)
	}
	if strings.Contains(out, "has_secret True") {
		t.Errorf("refused file leaked into the guest: %q", out)
	}
	if !strings.Contains(out, "hi") {
		t.Errorf("readable file should be visible: %q", out)
	}
}

func TestCopyBackFailureSurfaced(t *testing.T) {
	// A guest write that the sandbox FS cannot persist (exceeds MaxTotalBytes)
	// must surface as a non-zero exit, not be silently swallowed.
	fsys := fs.Mem().MaxBytes(16)
	_, errOut, c := run(fsys, nil, 0, "", "-c", "open('/big.txt','w').write('x'*10000)")
	if c == 0 {
		t.Errorf("a write that cannot persist should fail the run, code=%d", c)
	}
	if !strings.Contains(errOut, "python3") {
		t.Errorf("expected a diagnostic, got %q", errOut)
	}
}

func TestNetworkGates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	connect := fmt.Sprintf(
		"import socket\ns=socket.create_connection((%q,%d),timeout=2)\ns.sendall(b'x')\ns.close()\nprint('connected')",
		u.Hostname(), port,
	)

	// Denied by default: the dial gate refuses.
	if out, _, _ := run(nil, nil, 0, "", "-c", connect); strings.Contains(out, "connected") {
		t.Error("network should be denied by default")
	}
	// Allowed by IP: dial + send gates pass.
	access := net.Compile([]*net.AllowPolicy{net.Allow(u.Hostname()).Port(port).AllowPrivateIP()}, nil)
	if out, e, c := run(nil, access, 0, "", "-c", connect); c != 0 || !strings.Contains(out, "connected") {
		t.Errorf("allowed connect: out=%q err=%q code=%d", out, e, c)
	}
	// Allowed by hostname: the resolve gate is consulted.
	byHost := fmt.Sprintf("import socket\ns=socket.create_connection(('localhost',%d),timeout=2)\ns.close()\nprint('ok')", port)
	accessHost := net.Compile([]*net.AllowPolicy{net.Allow("localhost").Port(port).AllowPrivateIP()}, nil)
	if out, _, _ := run(nil, accessHost, 0, "", "-c", byHost); !strings.Contains(out, "ok") {
		t.Errorf("resolve-gated connect: %q", out)
	}
}

func TestSyntaxError(t *testing.T) {
	if _, _, c := run(nil, nil, 0, "", "-c", "def ("); c != 1 {
		t.Error("syntax error should exit 1")
	}
}
