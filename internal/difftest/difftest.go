// Package difftest is a differential/golden test harness for the sandboxed
// shell. Each fixture is a self-contained bash script under testdata/. Its
// expected result is recorded once from a real /bin/bash + host coreutils into
// a sibling .golden file (run the tests with SHEENA_RECORD=1), committed, and
// then replayed through Sheena in CI. A replay that diverges from the golden is
// a compatibility bug in Sheena's reimplementation.
//
// Goldens are the committed contract: normal test runs never write them, so a
// coreutils upgrade on a developer's laptop cannot silently rewrite the
// baseline. Re-recording is an explicit, reviewable action.
package difftest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/goccy/sheena"
	sfs "github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
)

// Result is the observable outcome of a script: exit status and streams.
type Result struct {
	Exit   int    `json:"exit"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

// Fixture is one differential test case loaded from testdata/.
type Fixture struct {
	Name         string // base name without extension
	Script       string // the bash source
	GoldenPath   string // path to the .golden file
	IgnoreStderr bool   // set by the `# difftest: ignore-stderr` directive
}

// Fixtures loads every *.sh fixture from dir, sorted by name.
func Fixtures(dir string) ([]Fixture, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []Fixture
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sh") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(e.Name(), ".sh")
		f := Fixture{
			Name:       name,
			Script:     string(src),
			GoldenPath: filepath.Join(dir, name+".golden"),
		}
		f.parseDirectives()
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// parseDirectives reads `# difftest: <token> ...` header comment lines.
func (f *Fixture) parseDirectives() {
	for line := range strings.SplitSeq(f.Script, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "#") {
			break // directives must be in the leading comment block
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, "#"))
		tokens, ok := strings.CutPrefix(rest, "difftest:")
		if !ok {
			continue
		}
		for tok := range strings.FieldsSeq(tokens) {
			if tok == "ignore-stderr" {
				f.IgnoreStderr = true
			}
		}
	}
}

// Record runs the fixture through the host's /bin/bash in a fresh, throwaway
// working directory with a minimal C-locale environment, capturing the real
// coreutils behavior. It is used only when re-recording goldens.
func Record(ctx context.Context, f Fixture) (Result, error) {
	dir, err := os.MkdirTemp("", "difftest-"+f.Name+"-")
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	// Running the fixture through the real bash is the entire point of recording
	// a golden; fixtures are trusted, developer-authored files in this repo.
	cmd := exec.CommandContext(ctx, "/bin/bash", "-c", f.Script) //nolint:gosec // G204: trusted local fixture
	cmd.Dir = dir
	// A fixed, minimal environment so recordings are as reproducible as the host
	// toolchain allows: C locale, UTC, no user dotfiles leaking in.
	cmd.Env = []string{
		"LC_ALL=C",
		"LANG=C",
		"TZ=UTC",
		"PATH=/usr/bin:/bin",
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	exit := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exit = ee.ExitCode()
		} else {
			return Result{}, fmt.Errorf("record %s: %w", f.Name, runErr)
		}
	}
	// A "command not found" means the recording host lacks a tool the fixture
	// uses (e.g. GNU-only `tac` on a BSD host). Baking that into a golden would
	// assert an accident of the host toolchain, so refuse to record it.
	if strings.Contains(stderr.String(), ": command not found") {
		return Result{}, fmt.Errorf(
			"record %s: host bash reported a missing command; record on a host "+
				"with the required coreutils:\n%s", f.Name, strings.TrimSpace(stderr.String()),
		)
	}
	return Result{Exit: exit, Stdout: stdout.String(), Stderr: stderr.String()}, nil
}

// Replay runs the fixture through Sheena with the full built-in command set over
// a fresh in-memory filesystem, the same confinement a real sandbox uses.
func Replay(ctx context.Context, f Fixture) (Result, error) {
	sb, err := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: sh.Core()},
		FS:      sfs.Mem(),
	})
	if err != nil {
		return Result{}, err
	}
	res, err := sb.ExecBash(ctx, f.Script)
	if err != nil {
		return Result{}, err
	}
	return Result{Exit: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr}, nil
}

// LoadGolden reads the recorded expectation for a fixture.
func LoadGolden(f Fixture) (Result, error) {
	data, err := os.ReadFile(f.GoldenPath)
	if err != nil {
		return Result{}, err
	}
	var r Result
	if err := json.Unmarshal(data, &r); err != nil {
		return Result{}, fmt.Errorf("parse golden %s: %w", f.GoldenPath, err)
	}
	return r, nil
}

// WriteGolden writes a recorded expectation, pretty-printed for reviewable diffs.
func WriteGolden(f Fixture, r Result) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(f.GoldenPath, append(data, '\n'), 0o600)
}

// Diff compares a replayed result against its golden, honoring the fixture's
// directives. It returns an empty string when they match, or a human-readable
// description of the first divergence.
func Diff(f Fixture, got, want Result) string {
	var b strings.Builder
	if got.Exit != want.Exit {
		fmt.Fprintf(&b, "exit: got %d, want %d\n", got.Exit, want.Exit)
	}
	if got.Stdout != want.Stdout {
		fmt.Fprintf(&b, "stdout:\n  got:  %q\n  want: %q\n", got.Stdout, want.Stdout)
	}
	if !f.IgnoreStderr && got.Stderr != want.Stderr {
		fmt.Fprintf(&b, "stderr:\n  got:  %q\n  want: %q\n", got.Stderr, want.Stderr)
	}
	return b.String()
}
