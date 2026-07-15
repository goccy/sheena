package sheena_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/sheena"
	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
)

func TestExecBash(t *testing.T) {
	sb, err := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: sh.Core(), WorkDir: "/work"},
		FS:      fs.Mem().Seed(map[string]string{"/work/a.txt": "hello\nworld\n"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err := sb.ExecBash(context.Background(), "cat a.txt | grep world")
	if err != nil {
		t.Fatal(err)
	}
	if r.Stdout != "world\n" || r.ExitCode != 0 || r.IsError {
		t.Errorf("unexpected result: %+v", r)
	}
}

func TestExecBashError(t *testing.T) {
	sb, _ := sheena.New(sheena.Policy{Command: sheena.CommandPolicy{Allow: sh.Core()}})
	r, err := sb.ExecBash(context.Background(), "cat missing.txt")
	if err != nil {
		t.Fatalf("exec err: %v", err)
	}
	if r.ExitCode != 1 || !r.IsError || r.Stderr == "" {
		t.Errorf("expected error result, got %+v", r)
	}
}

func TestDefaultDeny(t *testing.T) {
	// The zero policy allows no commands: cat is not registered.
	sb, _ := sheena.New(sheena.Policy{})
	r, _ := sb.ExecBash(context.Background(), "cat x")
	if r.ExitCode != 127 || !strings.Contains(r.Stderr, "command not found") {
		t.Errorf("expected command not found, got %+v", r)
	}
}

// TestExecBashConcurrentOutput exercises background jobs that write to the
// shared stdout concurrently. With no output cap configured (the default), the
// stream writers must still be serialized, so this must be clean under -race.
func TestExecBashConcurrentOutput(t *testing.T) {
	sb, err := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: sh.Core()},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Many background echoes racing to write the shared stdout buffer.
	script := "for i in $(seq 1 20); do echo line-$i & done; wait"
	for range 20 {
		if _, err := sb.ExecBash(context.Background(), script); err != nil {
			t.Fatalf("exec: %v", err)
		}
	}
}

// TestExecBashUnwaitedBackgroundRace: a background job that OUTLIVES the
// foreground (no wait) keeps writing after Run returns; reading the result
// buffers must be serialized against that write. Must be clean under -race.
func TestExecBashUnwaitedBackgroundRace(t *testing.T) {
	sb, err := sheena.New(sheena.Policy{Command: sheena.CommandPolicy{Allow: sh.Core()}})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 8 {
				// The `&` job runs on after the foreground `echo` completes and
				// ExecBash returns, still writing to the shared output buffer.
				_, _ = sb.ExecBash(context.Background(), "while :; do echo x; done & echo fg")
			}
		})
	}
	wg.Wait()
}

// TestExecBashNoStdinNoPanic: a command that reads standard input, invoked with
// no piped input and no file operand, must not panic (a tool call has a nil
// pipe). Regression: a SIGSEGV here would crash the whole agent process.
func TestExecBashNoStdinNoPanic(t *testing.T) {
	sb, err := sheena.New(sheena.Policy{Command: sheena.CommandPolicy{Allow: sh.Core()}})
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"cat", "head", "tail", "tee out.txt", "echo hi; cat"} {
		res, err := sb.ExecBash(context.Background(), cmd)
		if err != nil {
			t.Errorf("%q: unexpected error: %v", cmd, err)
		}
		if res.ExitCode != 0 {
			t.Errorf("%q: exit=%d stderr=%q", cmd, res.ExitCode, res.Stderr)
		}
	}
}

func TestFSPersistsAcrossCalls(t *testing.T) {
	sb, _ := sheena.New(sheena.Policy{Command: sheena.CommandPolicy{Allow: sh.Core()}})
	ctx := context.Background()
	if _, err := sb.ExecBash(ctx, "echo persisted > /f.txt"); err != nil {
		t.Fatal(err)
	}
	r, _ := sb.ExecBash(ctx, "cat /f.txt")
	if r.Stdout != "persisted\n" {
		t.Errorf("state did not persist: %q", r.Stdout)
	}
	if data, err := sb.FS().ReadFile("/f.txt"); err != nil || string(data) != "persisted\n" {
		t.Errorf("FS() read = %q, %v", data, err)
	}
}

func TestTools(t *testing.T) {
	sb, _ := sheena.New(sheena.Policy{Command: sheena.CommandPolicy{Allow: sh.Core()}})
	tools := sb.Tools()
	if len(tools) != 1 || tools[0].Name != "bash" {
		t.Fatalf("tools = %+v", tools)
	}
	if !strings.Contains(tools[0].Description, "grep") {
		t.Errorf("description should list commands: %q", tools[0].Description)
	}
	var schema map[string]any
	if err := json.Unmarshal(tools[0].InputSchema, &schema); err != nil {
		t.Errorf("input schema is not valid JSON: %v", err)
	}
	if schema["type"] != "object" {
		t.Errorf("schema type = %v", schema["type"])
	}
}

func TestCallTool(t *testing.T) {
	sb, _ := sheena.New(sheena.Policy{Command: sheena.CommandPolicy{Allow: sh.Core()}})
	ctx := context.Background()

	r, err := sb.CallTool(ctx, "bash", json.RawMessage(`{"command":"echo hi"}`))
	if err != nil || r.Stdout != "hi\n" {
		t.Errorf("call bash: %+v %v", r, err)
	}
	if _, err := sb.CallTool(ctx, "unknown", nil); err == nil {
		t.Error("expected error for unknown tool")
	}
	if _, err := sb.CallTool(ctx, "bash", json.RawMessage(`not json`)); err == nil {
		t.Error("expected error for invalid input")
	}
}

func TestResultString(t *testing.T) {
	cases := []struct {
		r    sheena.Result
		want string
	}{
		{sheena.Result{Stdout: "out\n"}, "out\n"},
		{sheena.Result{Stderr: "err\n"}, "err"},
		{sheena.Result{Stdout: "out\n", Stderr: "err\n"}, "out\n\nerr"},
		{sheena.Result{}, ""},
	}
	for _, c := range cases {
		if got := c.r.String(); got != c.want {
			t.Errorf("String(%+v) = %q, want %q", c.r, got, c.want)
		}
	}
}

// TestExecBashPanicContained: a malformed script that trips a panic inside the
// interpreter must be contained as a failed Result, not crash the host process
// (mvdan/sh v3.13.1 nil-derefs on an empty-named function like "()0").
func TestExecBashPanicContained(t *testing.T) {
	sb, err := sheena.New(sheena.Policy{Command: sheena.CommandPolicy{Allow: sh.Core()}})
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"()0", "() x", "!()00"} {
		res, err := sb.ExecBash(context.Background(), cmd)
		// A contained panic is reported (either as a Go error carrying the
		// recovered value, or as a rejected/failed Result) — never a host crash.
		if err == nil && !res.IsError {
			t.Errorf("%q: a contained panic should be reported: err=%v res=%+v", cmd, err, res)
		}
	}
	// The sandbox is still usable after a recovered panic.
	if r, _ := sb.ExecBash(context.Background(), "echo ok"); r.Stdout != "ok\n" {
		t.Errorf("sandbox broken after recovered panic: %+v", r)
	}
}

// TestNewNilCommand: a stray nil in the allow-list must not panic construction.
func TestNewNilCommand(t *testing.T) {
	sb, err := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Cat, nil}},
	})
	if err != nil {
		t.Fatalf("New with a nil command: %v", err)
	}
	// The valid command still works.
	if r, _ := sb.ExecBash(context.Background(), "echo hi | cat"); r.Stdout != "hi\n" {
		t.Errorf("cat should still work: %+v", r)
	}
}

func TestExecBashTimeout(t *testing.T) {
	sb, _ := sheena.New(sheena.Policy{Limits: sheena.Limits{Timeout: 50 * time.Millisecond}})
	done := make(chan sheena.Result, 1)
	go func() {
		res, _ := sb.ExecBash(context.Background(), "while true; do :; done")
		done <- res
	}()
	select {
	case res := <-done:
		// The deadline is reported on the Result (like the other limits), not as
		// a Go error.
		if !res.IsError || res.ExitCode == 0 {
			t.Errorf("timeout not reported on the result: %+v", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout was not enforced (call still blocked)")
	}
}

// TestExecBashTimeoutBoundsLatency: a builtin that ignores ctx (a huge seq) must
// not block the call past the deadline — the watchdog returns promptly even
// though the builtin's own goroutine may keep running.
func TestExecBashTimeoutBoundsLatency(t *testing.T) {
	sb, _ := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: sh.Core()},
		Limits:  sheena.Limits{Timeout: 50 * time.Millisecond},
	})
	start := time.Now()
	res, _ := sb.ExecBash(context.Background(), "seq 1 100000000 | tail -1")
	elapsed := time.Since(start)
	if elapsed > 3*time.Second {
		t.Errorf("call was not bounded by the timeout: took %v", elapsed)
	}
	if !res.IsError {
		t.Errorf("a timed-out call should flag IsError: %+v", res)
	}
}

func TestLimits(t *testing.T) {
	ctx := context.Background()

	// Command-count guard.
	sb, _ := sheena.New(sheena.Policy{Limits: sheena.Limits{MaxCommandCount: 5}})
	r, err := sb.ExecBash(ctx, "for i in 1 2 3 4 5 6 7 8 9 10; do :; done")
	if err != nil {
		t.Fatalf("cmd limit err: %v", err)
	}
	if !r.IsError || r.ExitCode == 0 {
		t.Errorf("command-count limit not reported: %+v", r)
	}

	// Output cap.
	sb2, _ := sheena.New(sheena.Policy{Limits: sheena.Limits{MaxOutputBytes: 10}})
	r2, err := sb2.ExecBash(ctx, "echo aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatalf("output cap err: %v", err)
	}
	if len(r2.Stdout) > 10 || !r2.IsError {
		t.Errorf("output not capped: %d bytes, %+v", len(r2.Stdout), r2)
	}

	// Under the cap: unaffected.
	sb3, _ := sheena.New(sheena.Policy{Limits: sheena.Limits{MaxOutputBytes: 100}})
	if r3, _ := sb3.ExecBash(ctx, "echo hi"); r3.Stdout != "hi\n" || r3.IsError {
		t.Errorf("under cap should be unaffected: %+v", r3)
	}
}

func TestExecBashTimeoutInactive(t *testing.T) {
	sb, _ := sheena.New(sheena.Policy{Limits: sheena.Limits{Timeout: time.Minute}})
	if r, err := sb.ExecBash(context.Background(), "echo ok"); err != nil || r.Stdout != "ok\n" {
		t.Errorf("result: %+v %v", r, err)
	}
}
