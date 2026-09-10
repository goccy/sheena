package js_test

import (
	"context"
	"strings"
	"testing"

	"github.com/goccy/sheena/fs"
)

// TestProcessExit asserts that process.exit is honored as a clean exit status
// rather than reported as a thrown error.
func TestProcessExit(t *testing.T) {
	out, errb, code := run(nil, 0, "", "-e", "console.log('before'); process.exit(3); console.log('after')")
	if code != 3 {
		t.Errorf("process.exit(3): code=%d, want 3", code)
	}
	if !strings.Contains(out, "before") || strings.Contains(out, "after") {
		t.Errorf("output around process.exit wrong: %q", out)
	}
	if strings.TrimSpace(errb) != "" {
		t.Errorf("process.exit(3) must not print an error, got stderr %q", errb)
	}

	if _, _, code := run(nil, 0, "", "-e", "process.exit(0)"); code != 0 {
		t.Errorf("process.exit(0): code=%d, want 0", code)
	}
	if _, _, code := run(nil, 0, "", "-e", "process.exit()"); code != 0 {
		t.Errorf("process.exit(): code=%d, want 0", code)
	}
}

// TestCanceledBeforeStart asserts a context that is already canceled before the
// script starts is honored: nothing runs and the exit is non-zero.
func TestCanceledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out, _, code := runCtx(ctx, fs.Mem(), 0, "", "-e", "print('ran')")
	if code == 0 || strings.Contains(out, "ran") {
		t.Errorf("pre-canceled context should not run the script: out=%q code=%d", out, code)
	}
}
