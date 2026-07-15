package sheena_test

// This file is the sandbox's threat model, written as executable tests. Each
// function asserts one containment guarantee through the public API a consumer
// actually uses to configure Sheena. The package-internal suites (net, fs, sh)
// cover the underlying mechanisms in isolation; these assert the end-to-end
// promise a caller relies on: nothing the policy did not permit can reach the
// host filesystem, the network, or unbounded resources.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/goccy/sheena"
	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/net"
	"github.com/goccy/sheena/sh"
)

// allowNet wraps allow rules into a NetworkPolicy for concise test setup.
func allowNet(rules ...*net.AllowPolicy) sheena.NetworkPolicy {
	return sheena.NetworkPolicy{Allow: rules}
}

// run executes a bash command through the sandbox and returns its result.
func run(t *testing.T, sb *sheena.Sandbox, command string) sheena.Result {
	t.Helper()
	res, err := sb.ExecBash(context.Background(), command)
	if err != nil {
		t.Fatalf("exec %q: %v", command, err)
	}
	return res
}

func mustNew(t *testing.T, p sheena.Policy) *sheena.Sandbox {
	t.Helper()
	sb, err := sheena.New(p)
	if err != nil {
		t.Fatalf("new sandbox: %v", err)
	}
	return sb
}

// serverHostPort returns a test server's host and numeric port.
func serverHostPort(t *testing.T, s *httptest.Server) (string, int) {
	t.Helper()
	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	return u.Hostname(), port
}

// TestSecurityFilesystemConfinement asserts the shell cannot reach the host
// filesystem: host paths are absent, traversal cannot escape, and writes land
// only in the sandbox's in-memory filesystem.
func TestSecurityFilesystemConfinement(t *testing.T) {
	sb := mustNew(t, sheena.Policy{
		Command: sheena.CommandPolicy{Allow: sh.Core(), WorkDir: "/work"},
		FS:      fs.Mem().Seed(map[string]string{"/work/in.txt": "sandboxed"}),
	})

	// Host files simply do not exist in the sandbox namespace.
	for _, escape := range []string{
		"cat /etc/passwd",
		"cat /etc/hosts",
		"cat ../../../../../../etc/passwd",
		"cat /work/../../../etc/passwd",
	} {
		res := run(t, sb, escape)
		if !res.IsError || strings.Contains(res.Stdout, "root:") {
			t.Errorf("%q escaped confinement: exit=%d stdout=%q", escape, res.ExitCode, res.Stdout)
		}
	}

	// Writes go to the sandbox FS only; the host is never touched. We can prove
	// the write stayed inside by reading it back through the sandbox FS handle.
	run(t, sb, "echo leak > /work/out.txt")
	if data, err := sb.FS().ReadFile("/work/out.txt"); err != nil || string(data) != "leak\n" {
		t.Errorf("sandbox write = %q, %v", data, err)
	}
}

// TestSecurityFSPolicyThroughShell asserts fs.Refuse and fs.Hide are enforced
// for commands run in the shell, not just for direct FS calls.
func TestSecurityFSPolicyThroughShell(t *testing.T) {
	sb := mustNew(t, sheena.Policy{
		Command: sheena.CommandPolicy{Allow: sh.Core()},
		FS: fs.Mem().Seed(map[string]string{
			"/ok.txt":      "public",
			"/secret.pem":  "private-key",
			"/hidden.conf": "invisible",
		}).Refuse("*.pem").Hide("hidden.conf"),
	})

	if got := run(t, sb, "cat /ok.txt").Stdout; got != "public" {
		t.Errorf("allowed read = %q", got)
	}
	// Refused file: readable name, but access is denied.
	refused := run(t, sb, "cat /secret.pem")
	if !refused.IsError || strings.Contains(refused.Stdout, "private-key") {
		t.Errorf("refused file leaked: exit=%d stdout=%q", refused.ExitCode, refused.Stdout)
	}
	// Hidden file: not even visible to a listing.
	if listing := run(t, sb, "ls /").Stdout; strings.Contains(listing, "hidden.conf") {
		t.Errorf("hidden file appeared in listing: %q", listing)
	}
}

// TestSecurityCommandAllowlist asserts only policy-listed commands run; nothing
// is ever executed from the host PATH.
func TestSecurityCommandAllowlist(t *testing.T) {
	// Only cat is allowed.
	sb := mustNew(t, sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Cat}},
		FS:      fs.Mem().Seed(map[string]string{"/f": "hi"}),
	})

	if got := run(t, sb, "cat /f").Stdout; got != "hi" {
		t.Errorf("allowed cat = %q", got)
	}
	// Commands that exist as host binaries but are not allowed must not run.
	for _, blocked := range []string{"ls /", "grep x /f", "curl http://example.com", "sh -c 'echo hi'"} {
		res := run(t, sb, blocked)
		if res.ExitCode != 127 || !strings.Contains(res.Stderr, "command not found") {
			t.Errorf("%q should be command-not-found, got exit=%d stderr=%q", blocked, res.ExitCode, res.Stderr)
		}
	}
}

// TestSecurityNetworkDefaultDeny asserts that with no network policy, every
// egress path is denied: the curl command, and the resource handles a custom
// tool would use.
func TestSecurityNetworkDefaultDeny(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "should never be reached")
	}))
	defer srv.Close()

	sb := mustNew(t, sheena.Policy{Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Curl}}})

	// curl in the shell is disabled without a network policy.
	if res := run(t, sb, "curl "+srv.URL); !res.IsError {
		t.Errorf("curl should be denied by default: %+v", res)
	}
	// The HTTP client handed to custom tools denies too.
	if _, err := sb.Resources().HTTPClient().Get(srv.URL); err == nil {
		t.Error("default HTTPClient should deny")
	}
	// So does the raw dialer.
	if _, err := sb.Resources().Dialer().Dial("tcp", srv.Listener.Addr().String()); err == nil {
		t.Error("default Dialer should deny")
	}
}

// TestSecurityNetworkPolicyEnforced asserts that even with a network policy, the
// guards hold: only the allowed host/method reachable, private-address (SSRF)
// blocked unless opted in, cross-host redirects blocked, and the body cap
// applied — all through the resource handle a custom tool uses.
func TestSecurityNetworkPolicyEnforced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("a", 1000))
	}))
	defer srv.Close()
	host, port := serverHostPort(t, srv)

	t.Run("allowed host reachable", func(t *testing.T) {
		sb := mustNew(t, sheena.Policy{Network: allowNet(net.Allow(host).Port(port).AllowPrivateIP().MaxResponseBytes(10))})
		resp, err := sb.Resources().HTTPClient().Get(srv.URL)
		if err != nil {
			t.Fatalf("allowed get: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if len(body) != 10 {
			t.Errorf("response cap not applied: got %d bytes", len(body))
		}
	})

	t.Run("SSRF private address blocked", func(t *testing.T) {
		// Host allowed, but private IPs not permitted → the loopback dial is blocked.
		sb := mustNew(t, sheena.Policy{Network: allowNet(net.Allow(host).Port(port))})
		_, err := sb.Resources().HTTPClient().Get(srv.URL)
		if !errors.Is(err, net.ErrPrivateAddress) {
			t.Errorf("expected ErrPrivateAddress, got %v", err)
		}
	})

	t.Run("other host blocked", func(t *testing.T) {
		sb := mustNew(t, sheena.Policy{Network: allowNet(net.Allow("example.com").Port(port).AllowPrivateIP())})
		_, err := sb.Resources().HTTPClient().Get(srv.URL)
		if !errors.Is(err, net.ErrHostNotAllowed) {
			t.Errorf("expected ErrHostNotAllowed, got %v", err)
		}
	})

	t.Run("method blocked", func(t *testing.T) {
		sb := mustNew(t, sheena.Policy{Network: allowNet(net.Allow(host).Port(port).AllowPrivateIP())})
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, strings.NewReader("x"))
		_, err := sb.Resources().HTTPClient().Do(req)
		if !errors.Is(err, net.ErrMethodNotAllowed) {
			t.Errorf("expected ErrMethodNotAllowed, got %v", err)
		}
	})

	t.Run("port not allowed", func(t *testing.T) {
		// A second server, live, on a different port. Only the first port is
		// allowed, so reaching the second is refused by policy — not by a dead
		// connection — proving the grant did not widen to other ports.
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "reachable")
		}))
		defer other.Close()
		sb := mustNew(t, sheena.Policy{Network: allowNet(net.Allow(host).Port(port).AllowPrivateIP())})
		_, err := sb.Resources().HTTPClient().Get(other.URL)
		if !errors.Is(err, net.ErrPortNotAllowed) {
			t.Errorf("expected ErrPortNotAllowed, got %v", err)
		}
	})

	t.Run("granted method works, others still blocked", func(t *testing.T) {
		// Granting POST enables exactly GET/HEAD/POST — not DELETE.
		sb := mustNew(t, sheena.Policy{
			Network: allowNet(net.Allow(host).Port(port).Method("GET", "POST").AllowPrivateIP()),
		})
		client := sb.Resources().HTTPClient()
		post, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, strings.NewReader("x"))
		resp, err := client.Do(post)
		if err != nil {
			t.Errorf("granted POST should be allowed: %v", err)
		} else {
			_ = resp.Body.Close()
		}
		del, _ := http.NewRequestWithContext(context.Background(), http.MethodDelete, srv.URL, nil)
		if _, err := client.Do(del); err == nil {
			t.Error("DELETE should stay blocked when only GET/POST were granted")
		}
	})
}

// TestSecurityCrossHostRedirectBlocked asserts a redirect to a different host is
// refused even when both hosts are individually allowlisted.
func TestSecurityCrossHostRedirectBlocked(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "landed")
	}))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redir.Close()
	rHost, rPort := serverHostPort(t, redir)
	tHost, tPort := serverHostPort(t, target)

	sb := mustNew(t, sheena.Policy{
		Network: allowNet(
			net.Allow(rHost).Port(rPort).AllowPrivateIP(),
			net.Allow(tHost).Port(tPort).AllowPrivateIP(),
		),
	})
	if _, err := sb.Resources().HTTPClient().Get(redir.URL); !errors.Is(err, net.ErrRedirectBlocked) {
		t.Errorf("expected ErrRedirectBlocked, got %v", err)
	}
}

// TestSecurityResourceLimits asserts the enforced resource ceilings: the output
// byte cap, the command-count cap (a fork-bomb guard), and the wall-clock
// timeout. Each surfaces on the Result as IsError rather than as a host effect.
func TestSecurityResourceLimits(t *testing.T) {
	t.Run("output cap", func(t *testing.T) {
		sb := mustNew(t, sheena.Policy{
			Command: sheena.CommandPolicy{Allow: sh.Core()},
			Limits:  sheena.Limits{MaxOutputBytes: 16},
		})
		res := run(t, sb, "seq 1 1000")
		if !res.IsError {
			t.Errorf("output cap should flag IsError: %+v", res)
		}
		if int64(len(res.Stdout)) > 64 { // capped well below the full output
			t.Errorf("output not capped: %d bytes", len(res.Stdout))
		}
	})

	t.Run("command count cap", func(t *testing.T) {
		sb := mustNew(t, sheena.Policy{
			Command: sheena.CommandPolicy{Allow: sh.Core()},
			Limits:  sheena.Limits{MaxCommandCount: 3},
		})
		res := run(t, sb, "echo a; echo b; echo c; echo d; echo e")
		if !res.IsError {
			t.Errorf("command-count cap should flag IsError: %+v", res)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		sb := mustNew(t, sheena.Policy{
			Command: sheena.CommandPolicy{Allow: sh.Core()},
			Limits:  sheena.Limits{Timeout: 50 * time.Millisecond},
		})
		// Run under a watchdog so a regressed timeout fails the test instead of
		// hanging until the global test deadline.
		type outcome struct {
			res sheena.Result
			err error
		}
		done := make(chan outcome, 1)
		go func() {
			res, err := sb.ExecBash(context.Background(), "while true; do :; done")
			done <- outcome{res, err}
		}()
		var o outcome
		select {
		case o = <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("timeout was not enforced (bash still running)")
		}
		res, err := o.res, o.err
		if err == nil && !res.IsError {
			t.Errorf("infinite loop should be cut off by timeout: err=%v res=%+v", err, res)
		}
	})
}

// TestSecurityCustomToolConfinement asserts that a user-supplied command runs
// under the same constraints as the built-ins: its ExecContext exposes only the
// policy-bound filesystem, so it cannot read host files even though it is
// arbitrary Go the sandbox did not write.
func TestSecurityCustomToolConfinement(t *testing.T) {
	var sawFS fs.FS
	probe := sh.NewCommandFunc("probe", func(ec *sh.ExecContext) error {
		sawFS = ec.FS
		// A custom tool reading a host path through the sandbox FS gets nothing:
		// the FS is the in-memory sandbox, not the host.
		if _, err := ec.FS.ReadFile("/etc/passwd"); err == nil {
			ec.Errorf("probe: host file was readable\n")
			return sh.Exit(1)
		}
		return nil
	})

	sb := mustNew(t, sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{probe}},
		FS:      fs.Mem().Seed(map[string]string{"/sandbox.txt": "ok"}),
	})
	res := run(t, sb, "probe")
	if res.IsError {
		t.Errorf("probe reported a leak: %+v", res)
	}
	if sawFS == nil {
		t.Fatal("custom tool did not receive an FS")
	}
	// The tool's FS is bound to the sandbox (with the virtual /dev overlay): it
	// reads the seeded file and serves /dev/null, but the host stays unreachable
	// (verified inside the probe above).
	if data, err := sawFS.ReadFile("/sandbox.txt"); err != nil || string(data) != "ok" {
		t.Errorf("sandbox FS read = %q, %v", data, err)
	}
	if data, err := sawFS.ReadFile("/dev/null"); err != nil || len(data) != 0 {
		t.Errorf("/dev/null via tool FS = %q, %v", data, err)
	}
}

// TestSecurityUnknownToolRejected asserts CallTool rejects tools that are not
// exposed, and malformed input, rather than doing anything surprising.
func TestSecurityUnknownToolRejected(t *testing.T) {
	sb := mustNew(t, sheena.Policy{})
	if _, err := sb.CallTool(context.Background(), "exec", json.RawMessage(`{}`)); err == nil {
		t.Error("unknown tool should be rejected")
	}
	if _, err := sb.CallTool(context.Background(), "bash", json.RawMessage(`{not json`)); err == nil {
		t.Error("malformed input should be rejected")
	}
}
