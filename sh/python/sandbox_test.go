package python_test

// These tests exercise the full sheena.Policy -> python path: they build a real
// Sandbox with New(Policy) and drive it through ExecBash, confirming the
// sandbox's filesystem confinement, network policy, resource limits, and
// environment isolation all actually reach the wasm interpreter — i.e. that a
// dangerous operation attempted from Python is blocked by the same policy that
// governs the shell.

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/goccy/sheena"
	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/net"
	"github.com/goccy/sheena/sh"
	"github.com/goccy/sheena/sh/python"
)

// pyPolicy runs a Python program through a Sandbox built from policy: it seeds
// the program as /prog.py (plus any extra files), enables python3, and executes
// `python3 /prog.py` via ExecBash — the same entry point an agent's tool call
// takes. It returns the Result the caller (the model) would observe.
func pyPolicy(t *testing.T, policy sheena.Policy, script string, extra map[string]string) sheena.Result {
	t.Helper()
	seed := map[string]string{"/prog.py": script}
	maps.Copy(seed, extra)
	policy.FS = fs.Mem().Seed(seed)
	policy.Command.Allow = append(policy.Command.Allow, python.Python)
	sb, err := sheena.New(policy)
	if err != nil {
		t.Fatalf("new sandbox: %v", err)
	}
	res, err := sb.ExecBash(context.Background(), "python3 /prog.py")
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	return res
}

// TestPolicyFilesystemConfinement: Python cannot reach the host filesystem, but
// the sandbox's own files are readable.
func TestPolicyFilesystemConfinement(t *testing.T) {
	script := "try:\n" +
		"    d = open('/etc/passwd').read()\n" +
		"    print('LEAK', d[:20])\n" +
		"except Exception as e:\n" +
		"    print('blocked', type(e).__name__)\n" +
		"print(open('/data/ok.txt').read())"
	res := pyPolicy(t, sheena.Policy{}, script, map[string]string{"/data/ok.txt": "sandboxed"})
	if res.IsError {
		t.Fatalf("unexpected error: %+v", res)
	}
	if strings.Contains(res.Stdout, "LEAK") || strings.Contains(res.Stdout, "root:") {
		t.Errorf("host file was readable from Python: %q", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "blocked FileNotFoundError") {
		t.Errorf("expected host read to be blocked, got %q", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "sandboxed") {
		t.Errorf("sandbox file should be readable, got %q", res.Stdout)
	}
}

// TestPolicyEnvNotLeaked: the host environment does not reach Python.
func TestPolicyEnvNotLeaked(t *testing.T) {
	t.Setenv("SHEENA_HOST_SECRET", "do-not-leak")
	script := "import os\nprint('SECRET', os.environ.get('SHEENA_HOST_SECRET'))"
	res := pyPolicy(t, sheena.Policy{}, script, nil)
	if strings.Contains(res.Stdout, "do-not-leak") {
		t.Errorf("host env leaked into Python: %q", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "SECRET None") {
		t.Errorf("expected the host secret to be absent, got %q", res.Stdout)
	}
}

// TestPolicyNoHostSubprocess: Python cannot spawn host processes.
func TestPolicyNoHostSubprocess(t *testing.T) {
	// subprocess cannot execute a host command.
	sub := "import subprocess\n" +
		"try:\n" +
		"    print('OUT', subprocess.check_output(['id']))\n" +
		"except Exception as e:\n" +
		"    print('blocked', type(e).__name__)"
	if res := pyPolicy(t, sheena.Policy{}, sub, nil); strings.Contains(res.Stdout, "OUT") {
		t.Errorf("subprocess executed a host command: %q", res.Stdout)
	}
	// os.system is not even available in the sandboxed build.
	res := pyPolicy(t, sheena.Policy{}, "import os\nprint(os.system('id'))", nil)
	if !res.IsError {
		t.Errorf("os.system should be unavailable, got %+v", res)
	}
	// os.popen / subprocess.Popen spawn a HOST process (the wasm CPython's
	// posix_spawn runs a host binary, escaping the sandbox FS/net policy), so they
	// must be denied too — not only os.system/check_output.
	for _, prog := range []string{
		"import os\nprint(os.popen('id').read())",
		"import subprocess\nprint(subprocess.Popen(['id'], stdout=subprocess.PIPE).communicate()[0])",
	} {
		if r := pyPolicy(t, sheena.Policy{}, prog, nil); strings.Contains(r.Stdout, "uid=") {
			t.Errorf("host subprocess reached the host: %q", r.Stdout)
		}
	}
	// A spawn must not be able to create a file on the host.
	probe := filepath.Join(t.TempDir(), "escape")
	pyPolicy(t, sheena.Policy{}, "import os\nos.popen('touch "+probe+"').read()", nil)
	if _, err := os.Stat(probe); err == nil {
		t.Error("python subprocess created a host file (sandbox escape)")
	}
}

// connectScript is a Python program that tries to open a TCP connection and
// prints "connected" on success or "blocked <ExceptionType>" on failure.
func connectScript(host string, port int) string {
	return "import socket\n" +
		"try:\n" +
		"    s = socket.create_connection((" + strconv.Quote(host) + ", " + strconv.Itoa(port) + "), timeout=2)\n" +
		"    s.close()\n" +
		"    print('connected')\n" +
		"except Exception as e:\n" +
		"    print('blocked', type(e).__name__)"
}

func serverHostPort(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	return u.Hostname(), port
}

// TestPolicyNetwork: Python's sockets are governed by Policy.Network — denied by
// default, permitted only for an allowed host.
func TestPolicyNetwork(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	host, port := serverHostPort(t, srv)
	connect := connectScript(host, port)

	// No network policy -> denied.
	if res := pyPolicy(t, sheena.Policy{}, connect, nil); strings.Contains(res.Stdout, "connected") {
		t.Errorf("network should be denied by default, got %q", res.Stdout)
	}
	// Explicitly allowed host/port -> permitted.
	allowed := sheena.Policy{Network: sheena.NetworkPolicy{Allow: []*net.AllowPolicy{net.Allow(host).Port(port).AllowPrivateIP()}}}
	if res := pyPolicy(t, allowed, connect, nil); !strings.Contains(res.Stdout, "connected") {
		t.Errorf("allowed host should connect, got %q", res.Stdout)
	}
}

// TestPolicyNetworkLeastPrivilege: allowing one host:port grants exactly that —
// a different, live port on the same host is still blocked by the policy (not by
// a connection error), so the grant cannot be over-broad.
func TestPolicyNetworkLeastPrivilege(t *testing.T) {
	allowed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer allowed.Close()
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer other.Close()

	host, allowedPort := serverHostPort(t, allowed)
	otherHost, otherPort := serverHostPort(t, other)

	policy := sheena.Policy{Network: sheena.NetworkPolicy{Allow: []*net.AllowPolicy{net.Allow(host).Port(allowedPort).AllowPrivateIP()}}}

	// The exact allowed endpoint connects.
	if res := pyPolicy(t, policy, connectScript(host, allowedPort), nil); !strings.Contains(res.Stdout, "connected") {
		t.Errorf("allowed host:port should connect, got %q", res.Stdout)
	}
	// A different port — on a server that IS listening — is refused by the policy,
	// proving the grant did not implicitly widen to other ports.
	if res := pyPolicy(t, policy, connectScript(otherHost, otherPort), nil); strings.Contains(res.Stdout, "connected") {
		t.Errorf("a non-allowed but live port must be blocked by policy, got %q", res.Stdout)
	}
}

// TestPolicyCommandGrantExact: enabling one command grants exactly that command
// and nothing else — enabling python3 does not enable the core commands, and
// vice versa.
func TestPolicyCommandGrantExact(t *testing.T) {
	seed := map[string]string{"/p.py": "print('hi')", "/f.txt": "data"}

	// Granting python3 must not grant the core commands.
	sb, err := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{python.Python}},
		FS:      fs.Mem().Seed(seed),
	})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := sb.ExecBash(context.Background(), "python3 /p.py"); r.IsError {
		t.Errorf("python3 should run when granted: %+v", r)
	}
	for _, cmd := range []string{"cat /f.txt", "grep x /f.txt", "ls /"} {
		if r, _ := sb.ExecBash(context.Background(), cmd); r.ExitCode != 127 {
			t.Errorf("granting python3 must not grant %q, got exit %d", cmd, r.ExitCode)
		}
	}

	// Conversely, granting cat must not grant python3.
	sb2, err := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Cat}},
		FS:      fs.Mem().Seed(seed),
	})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := sb2.ExecBash(context.Background(), "cat /f.txt"); r.Stdout != "data" {
		t.Errorf("cat should run when granted: %+v", r)
	}
	if r, _ := sb2.ExecBash(context.Background(), "python3 /p.py"); r.ExitCode != 127 {
		t.Errorf("granting cat must not grant python3, got exit %d", r.ExitCode)
	}
}

// TestPolicyFilesystemScopedGrant: granting the filesystem to Python is scoped —
// a Hidden file stays invisible, the rest is readable, and an allowed write
// persists back into the sandbox filesystem (and only there).
func TestPolicyFilesystemScopedGrant(t *testing.T) {
	script := "import os\n" +
		"print('hidden', os.path.exists('/data/hidden.txt'))\n" +
		"print('pub', open('/data/pub.txt').read())\n" +
		"open('/out.txt', 'w').write('written')"
	sb, err := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{python.Python}},
		FS: fs.Mem().Seed(map[string]string{
			"/data/pub.txt":    "public",
			"/data/hidden.txt": "SECRET",
			"/prog.py":         script,
		}).Hide("hidden.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := sb.ExecBash(context.Background(), "python3 /prog.py")
	if err != nil || res.IsError {
		t.Fatalf("run: err=%v res=%+v", err, res)
	}
	if !strings.Contains(res.Stdout, "hidden False") {
		t.Errorf("a Hidden file must be invisible to Python, got %q", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "pub public") {
		t.Errorf("a granted file should be readable, got %q", res.Stdout)
	}
	// The allowed write reached the sandbox filesystem.
	if data, rerr := sb.FS().ReadFile("/out.txt"); rerr != nil || string(data) != "written" {
		t.Errorf("a granted write should persist in the sandbox FS: %q, %v", data, rerr)
	}
}

// TestPolicyMemoryLimit: Policy.Limits.MaxMemoryBytes caps Python's memory.
func TestPolicyMemoryLimit(t *testing.T) {
	policy := sheena.Policy{Limits: sheena.Limits{MaxMemoryBytes: 128 << 20}}
	res := pyPolicy(t, policy, "b = bytearray(1 << 30)\nprint('ALLOCATED')", nil)
	if !res.IsError || strings.Contains(res.Stdout, "ALLOCATED") {
		t.Errorf("memory cap should stop the 1 GiB allocation, got %+v", res)
	}
}

// TestPolicyTimeout: Policy.Limits.Timeout interrupts a runaway Python program.
func TestPolicyTimeout(t *testing.T) {
	policy := sheena.Policy{Limits: sheena.Limits{Timeout: 500 * time.Millisecond}}
	done := make(chan sheena.Result, 1)
	go func() {
		sb, _ := sheena.New(sheena.Policy{
			Command: sheena.CommandPolicy{Allow: []sh.Command{python.Python}},
			FS:      fs.Mem().Seed(map[string]string{"/loop.py": "while True:\n    pass"}),
			Limits:  policy.Limits,
		})
		res, _ := sb.ExecBash(context.Background(), "python3 /loop.py")
		done <- res
	}()
	select {
	case res := <-done:
		if !res.IsError {
			t.Errorf("runaway loop should be interrupted, got %+v", res)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("timeout was not enforced (python still running)")
	}
}
