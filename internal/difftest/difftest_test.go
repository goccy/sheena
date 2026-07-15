package difftest_test

import (
	"os"
	"testing"

	"github.com/goccy/sheena/internal/difftest"
)

const fixturesDir = "testdata"

// recording reports whether goldens should be (re)captured from the host bash.
func recording() bool { return os.Getenv("SHEENA_RECORD") == "1" }

// TestDifferential replays every fixture through Sheena and asserts it matches
// the golden recorded from a real /bin/bash. Set SHEENA_RECORD=1 to instead
// re-record the goldens from the host toolchain (a manual, reviewable step).
func TestDifferential(t *testing.T) {
	fixtures, err := difftest.Fixtures(fixturesDir)
	if err != nil {
		t.Fatalf("load fixtures: %v", err)
	}
	if len(fixtures) == 0 {
		t.Fatalf("no fixtures found in %s", fixturesDir)
	}

	for _, f := range fixtures {
		t.Run(f.Name, func(t *testing.T) {
			ctx := t.Context()

			if recording() {
				rec, err := difftest.Record(ctx, f)
				if err != nil {
					t.Fatalf("record: %v", err)
				}
				if err := difftest.WriteGolden(f, rec); err != nil {
					t.Fatalf("write golden: %v", err)
				}
				t.Logf("recorded golden for %s (exit=%d)", f.Name, rec.Exit)
				return
			}

			want, err := difftest.LoadGolden(f)
			if err != nil {
				t.Fatalf("load golden (run with SHEENA_RECORD=1 to create it): %v", err)
			}
			got, err := difftest.Replay(ctx, f)
			if err != nil {
				t.Fatalf("replay: %v", err)
			}
			if diff := difftest.Diff(f, got, want); diff != "" {
				t.Errorf("sheena diverges from real bash:\n%s", diff)
			}
		})
	}
}
