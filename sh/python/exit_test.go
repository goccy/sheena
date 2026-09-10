package python_test

import (
	"strings"
	"testing"
)

// TestSysExit asserts that sys.exit is honored as a clean exit status, like the
// real python3, rather than being reported as an exception.
func TestSysExit(t *testing.T) {
	out, errb, code := run(nil, nil, 0, "", "-c", "print('before'); import sys; sys.exit(3)")
	if code != 3 {
		t.Errorf("sys.exit(3): code=%d, want 3", code)
	}
	if !strings.Contains(out, "before") {
		t.Errorf("output before sys.exit should be kept, got %q", out)
	}
	if strings.TrimSpace(errb) != "" {
		t.Errorf("sys.exit(3) must not print an exception, got stderr %q", errb)
	}

	if _, _, code := run(nil, nil, 0, "", "-c", "import sys; sys.exit(0)"); code != 0 {
		t.Errorf("sys.exit(0): code=%d, want 0", code)
	}
	if _, _, code := run(nil, nil, 0, "", "-c", "import sys; sys.exit()"); code != 0 {
		t.Errorf("sys.exit(): code=%d, want 0", code)
	}
}

// TestUncaughtExceptionReportsTraceback asserts an uncaught exception yields
// exit 1 and a traceback on stderr.
func TestUncaughtExceptionReportsTraceback(t *testing.T) {
	_, errb, code := run(nil, nil, 0, "", "-c", "raise ValueError('kaboom')")
	if code != 1 {
		t.Errorf("uncaught exception: code=%d, want 1", code)
	}
	if !strings.Contains(errb, "ValueError") || !strings.Contains(errb, "kaboom") {
		t.Errorf("stderr should carry the exception, got %q", errb)
	}
}

// TestDashCWithoutArgument asserts a bare -c is a usage error (exit 2).
func TestDashCWithoutArgument(t *testing.T) {
	_, errb, code := run(nil, nil, 0, "", "-c")
	if code != 2 || !strings.Contains(errb, "argument expected") {
		t.Errorf("bare -c: code=%d stderr=%q", code, errb)
	}
}
