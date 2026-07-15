package difftest_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/sheena/internal/difftest"
)

func writeFile(t *testing.T, path, content string) error {
	t.Helper()
	return os.WriteFile(path, []byte(content), 0o600)
}

func mkdir(t *testing.T, path string) error {
	t.Helper()
	return os.Mkdir(path, 0o700)
}

func TestFixturesLoadAndDirectives(t *testing.T) {
	fixtures, err := difftest.Fixtures("testdata")
	if err != nil {
		t.Fatalf("Fixtures: %v", err)
	}
	byName := map[string]difftest.Fixture{}
	for _, f := range fixtures {
		byName[f.Name] = f
	}
	if f, ok := byName["stderr_ignored"]; !ok {
		t.Fatal("stderr_ignored fixture missing")
	} else if !f.IgnoreStderr {
		t.Error("stderr_ignored should have IgnoreStderr set via directive")
	}
	if f := byName["echo_pipe_tr"]; f.IgnoreStderr {
		t.Error("echo_pipe_tr should not ignore stderr")
	}
}

func TestFixturesMissingDir(t *testing.T) {
	if _, err := difftest.Fixtures(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("expected error for missing dir")
	}
}

func TestRecordSimple(t *testing.T) {
	f := difftest.Fixture{Name: "inline", Script: "echo hi; exit 3"}
	got, err := difftest.Record(t.Context(), f)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if got.Exit != 3 || got.Stdout != "hi\n" {
		t.Errorf("Record = %+v, want exit 3 stdout %q", got, "hi\n")
	}
}

func TestRecordRejectsMissingCommand(t *testing.T) {
	f := difftest.Fixture{Name: "missing", Script: "definitely_not_a_real_command_xyz"}
	_, err := difftest.Record(t.Context(), f)
	if err == nil || !strings.Contains(err.Error(), "missing command") {
		t.Errorf("expected missing-command error, got %v", err)
	}
}

func TestGoldenRoundTrip(t *testing.T) {
	f := difftest.Fixture{
		Name:       "rt",
		GoldenPath: filepath.Join(t.TempDir(), "rt.golden"),
	}
	want := difftest.Result{Exit: 2, Stdout: "out\n", Stderr: "err\n"}
	if err := difftest.WriteGolden(f, want); err != nil {
		t.Fatalf("WriteGolden: %v", err)
	}
	got, err := difftest.LoadGolden(f)
	if err != nil {
		t.Fatalf("LoadGolden: %v", err)
	}
	if got != want {
		t.Errorf("round trip = %+v, want %+v", got, want)
	}
}

func TestLoadGoldenErrors(t *testing.T) {
	// Missing file.
	miss := difftest.Fixture{GoldenPath: filepath.Join(t.TempDir(), "absent.golden")}
	if _, err := difftest.LoadGolden(miss); err == nil {
		t.Error("expected error for missing golden")
	}
}

func TestLoadGoldenMalformed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.golden")
	if err := writeFile(t, path, "{ not json"); err != nil {
		t.Fatal(err)
	}
	if _, err := difftest.LoadGolden(difftest.Fixture{GoldenPath: path}); err == nil {
		t.Error("expected parse error for malformed golden")
	}
}

func TestFixturesSkipsNonScripts(t *testing.T) {
	dir := t.TempDir()
	if err := writeFile(t, filepath.Join(dir, "keep.sh"), "echo hi\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(t, filepath.Join(dir, "notes.txt"), "ignore me\n"); err != nil {
		t.Fatal(err)
	}
	if err := mkdir(t, filepath.Join(dir, "subdir.sh")); err != nil {
		t.Fatal(err)
	}
	fixtures, err := difftest.Fixtures(dir)
	if err != nil {
		t.Fatalf("Fixtures: %v", err)
	}
	if len(fixtures) != 1 || fixtures[0].Name != "keep" {
		t.Errorf("expected only keep.sh, got %+v", fixtures)
	}
}

func TestDiff(t *testing.T) {
	base := difftest.Result{Exit: 0, Stdout: "a", Stderr: "e"}

	// Identical -> no diff.
	if d := difftest.Diff(difftest.Fixture{}, base, base); d != "" {
		t.Errorf("identical results should not diff: %s", d)
	}
	// Exit mismatch.
	if d := difftest.Diff(difftest.Fixture{}, difftest.Result{Exit: 1}, base); !strings.Contains(d, "exit") {
		t.Errorf("expected exit diff, got %q", d)
	}
	// Stdout mismatch.
	other := difftest.Result{Exit: 0, Stdout: "b", Stderr: "e"}
	if d := difftest.Diff(difftest.Fixture{}, other, base); !strings.Contains(d, "stdout") {
		t.Errorf("expected stdout diff, got %q", d)
	}
	// Stderr mismatch is reported by default...
	errDiff := difftest.Result{Exit: 0, Stdout: "a", Stderr: "x"}
	if d := difftest.Diff(difftest.Fixture{}, errDiff, base); !strings.Contains(d, "stderr") {
		t.Errorf("expected stderr diff, got %q", d)
	}
	// ...but suppressed when the fixture ignores stderr.
	if d := difftest.Diff(difftest.Fixture{IgnoreStderr: true}, errDiff, base); d != "" {
		t.Errorf("ignore-stderr should suppress stderr diff, got %q", d)
	}
}
