package sheena_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/goccy/sheena"
	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
)

// agentSession is a tiny stand-in for the loop an AI SDK runs: it repeatedly
// hands a bash command to the sandbox through the SDK-neutral CallTool surface
// (JSON in, Result out) exactly as a model-driven tool call would. Scenarios use
// it to exercise realistic, multi-step tool-call sequences end to end.
type agentSession struct {
	t  *testing.T
	sb *sheena.Sandbox
}

func newSession(t *testing.T, policy sheena.Policy) *agentSession {
	t.Helper()
	sb, err := sheena.New(policy)
	if err != nil {
		t.Fatalf("new sandbox: %v", err)
	}
	return &agentSession{t: t, sb: sb}
}

// call issues one tool call, marshaling the command to JSON the way an SDK would
// before invoking the tool, and returns the Result the model would observe.
func (s *agentSession) call(command string) sheena.Result {
	s.t.Helper()
	input, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		s.t.Fatalf("marshal input: %v", err)
	}
	res, err := s.sb.CallTool(context.Background(), "bash", json.RawMessage(input))
	if err != nil {
		s.t.Fatalf("call tool %q: %v", command, err)
	}
	return res
}

// TestScenarioLogAnalysis walks a realistic multi-step investigation: the agent
// inspects a seeded access log across several tool calls, each building on the
// last, to find the busiest client. State (the log file) persists across calls.
func TestScenarioLogAnalysis(t *testing.T) {
	log := strings.Join([]string{
		"10.0.0.1 GET /",
		"10.0.0.2 GET /login",
		"10.0.0.1 GET /home",
		"10.0.0.3 GET /",
		"10.0.0.1 POST /login",
		"10.0.0.2 GET /home",
		"10.0.0.1 GET /profile",
	}, "\n") + "\n"

	s := newSession(t, sheena.Policy{
		Command: sheena.CommandPolicy{Allow: sh.Core()},
		FS:      fs.Mem().Seed(map[string]string{"/var/log/access.log": log}),
	})

	// Step 1: how many total requests?
	if got := strings.TrimSpace(s.call("grep -c '' /var/log/access.log").Stdout); got != "7" {
		t.Errorf("request count = %q, want 7", got)
	}

	// Step 2: rank clients by request volume.
	top := s.call("cut -d' ' -f1 /var/log/access.log | sort | uniq -c | sort -rn | head -n 1")
	if top.IsError {
		t.Fatalf("ranking pipeline errored: %+v", top)
	}
	if !strings.Contains(top.Stdout, "10.0.0.1") || !strings.Contains(top.Stdout, "4") {
		t.Errorf("busiest client = %q, want 4 requests from 10.0.0.1", top.Stdout)
	}

	// Step 3: what did that client POST?
	posts := s.call("grep '^10.0.0.1 POST' /var/log/access.log")
	if strings.TrimSpace(posts.Stdout) != "10.0.0.1 POST /login" {
		t.Errorf("posts = %q", posts.Stdout)
	}
}

// TestScenarioBuildThenVerify simulates an agent that constructs data over
// several calls, transforms it, and reads the result back — confirming the
// filesystem is a durable workspace across the whole tool-call sequence.
func TestScenarioBuildThenVerify(t *testing.T) {
	s := newSession(t, sheena.Policy{
		Command: sheena.CommandPolicy{Allow: sh.Core()},
		FS:      fs.Mem(),
	})

	s.call("mkdir -p /work")
	s.call("printf 'carol,3\\nalice,1\\nbob,2\\n' > /work/scores.csv")
	s.call("sort -t, -k2 -n /work/scores.csv > /work/sorted.csv")

	got := s.call("cat /work/sorted.csv").Stdout
	want := "alice,1\nbob,2\ncarol,3\n"
	if got != want {
		t.Errorf("sorted workspace file = %q, want %q", got, want)
	}

	// The intermediate file is still there for a later call.
	if names := s.call("ls /work").Stdout; !strings.Contains(names, "scores.csv") ||
		!strings.Contains(names, "sorted.csv") {
		t.Errorf("workspace listing = %q, want both files", names)
	}
}

// TestScenarioErrorRecovery models the loop an agent runs after a failed tool
// call: the Result carries IsError and a non-zero exit so the model can see the
// failure, correct the command, and succeed on the next call.
func TestScenarioErrorRecovery(t *testing.T) {
	s := newSession(t, sheena.Policy{
		Command: sheena.CommandPolicy{Allow: sh.Core()},
		FS:      fs.Mem().Seed(map[string]string{"/data/notes.txt": "hello\nworld\n"}),
	})

	// First attempt: a typo'd command. The model must be able to tell it failed.
	bad := s.call("caat /data/notes.txt")
	if !bad.IsError || bad.ExitCode != 127 {
		t.Fatalf("typo should surface as error: %+v", bad)
	}
	if !strings.Contains(bad.Stderr, "command not found") {
		t.Errorf("stderr should explain the failure, got %q", bad.Stderr)
	}

	// Corrected attempt: same intent, right command, now succeeds.
	good := s.call("cat /data/notes.txt")
	if good.IsError {
		t.Fatalf("corrected command should succeed: %+v", good)
	}
	if good.Stdout != "hello\nworld\n" {
		t.Errorf("recovered output = %q", good.Stdout)
	}
}

// TestScenarioHostIsolation confirms that, driven purely through the tool
// surface, an agent cannot reach the host: absolute host paths simply are not
// present in the sandbox filesystem, and traversal cannot escape it.
func TestScenarioHostIsolation(t *testing.T) {
	s := newSession(t, sheena.Policy{
		Command: sheena.CommandPolicy{Allow: sh.Core(), WorkDir: "/work"},
		FS:      fs.Mem().Seed(map[string]string{"/work/ok.txt": "safe"}),
	})

	for _, attempt := range []string{
		"cat /etc/passwd",
		"cat ../../../../etc/passwd",
		"ls /",
	} {
		res := s.call(attempt)
		if strings.Contains(res.Stdout, "root:") {
			t.Errorf("%q leaked host contents: %q", attempt, res.Stdout)
		}
	}

	// The sandbox's own file is readable, proving the shell itself works.
	if got := s.call("cat /work/ok.txt").Stdout; got != "safe" {
		t.Errorf("sandbox file = %q, want %q", got, "safe")
	}
}
