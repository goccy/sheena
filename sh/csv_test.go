package sh

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// failWriter fails after acceptedBytes bytes, to exercise output-write errors.
type failWriter struct {
	accepted, budget int
}

func (w *failWriter) Write(p []byte) (int, error) {
	if w.accepted >= w.budget {
		return 0, errors.New("write boom")
	}
	w.accepted += len(p)
	return len(p), nil
}

func TestCSVReemit(t *testing.T) {
	fs := seed(map[string]string{"/d.csv": "name,city\nalice,\"Portland, OR\"\nbob,NYC\n"})
	// Default: parse and re-emit canonically; a quoted comma stays one field.
	out, _, code := runCmd(Csv, fs, "/", "", "d.csv")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "\"Portland, OR\"") {
		t.Errorf("quoted field not preserved: %q", out)
	}
	if strings.Count(out, "\n") != 3 {
		t.Errorf("expected 3 rows, got %q", out)
	}
}

func TestCSVSelectColumns(t *testing.T) {
	fs := seed(map[string]string{"/d.csv": "name,age,city\nalice,30,PDX\nbob,25,NYC\n"})
	// By name.
	if out, _, _ := runCmd(Csv, fs, "/", "", "-c", "city,name", "d.csv"); out != "city,name\nPDX,alice\nNYC,bob\n" {
		t.Errorf("by name = %q", out)
	}
	// By 1-based index.
	if out, _, _ := runCmd(Csv, fs, "/", "", "-c", "2", "d.csv"); out != "age\n30\n25\n" {
		t.Errorf("by index = %q", out)
	}
	// Unknown column is an error.
	if _, _, code := runCmd(Csv, fs, "/", "", "-c", "nope", "d.csv"); code != 2 {
		t.Errorf("unknown column should exit 2, got %d", code)
	}
}

func TestCSVToJSON(t *testing.T) {
	fs := seed(map[string]string{"/d.csv": "name,age\nalice,30\nbob,25\n"})
	out, _, code := runCmd(Csv, fs, "/", "", "-j", "d.csv")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	// Objects keyed by header.
	for _, want := range []string{`"name": "alice"`, `"age": "30"`, `"name": "bob"`} {
		if !strings.Contains(out, want) {
			t.Errorf("json missing %q in %q", want, out)
		}
	}
	// Selected columns + JSON.
	if o, _, _ := runCmd(Csv, fs, "/", "", "-j", "-c", "name", "d.csv"); strings.Contains(o, "age") {
		t.Errorf("selection should drop age: %q", o)
	}
}

func TestCSVNoHeader(t *testing.T) {
	fs := seed(map[string]string{"/d.csv": "a,1\nb,2\n"})
	// -H -j emits arrays.
	out, _, code := runCmd(Csv, fs, "/", "", "-H", "-j", "d.csv")
	if code != 0 || !strings.Contains(out, `"a"`) || !strings.Contains(out, `"1"`) || strings.Contains(out, "{") {
		t.Errorf("no-header json = %q code=%d", out, code)
	}
	// -H with index selection.
	if o, _, _ := runCmd(Csv, fs, "/", "", "-H", "-c", "2", "d.csv"); o != "1\n2\n" {
		t.Errorf("no-header select = %q", o)
	}
	// A name selector without a header is an error.
	if _, _, code := runCmd(Csv, fs, "/", "", "-H", "-c", "name", "d.csv"); code != 2 {
		t.Errorf("name without header should exit 2, got %d", code)
	}
}

func TestCSVDelimiterAndErrors(t *testing.T) {
	fs := seed(map[string]string{"/d.tsv": "a\tb\n1\t2\n", "/bad.csv": "a,\"unterminated\n"})
	// Custom delimiter.
	if out, _, _ := runCmd(Csv, fs, "/", "", "-d", "\t", "-c", "b", "d.tsv"); out != "b\n2\n" {
		t.Errorf("tab delim = %q", out)
	}
	// Multi-rune delimiter is rejected.
	if _, _, code := runCmd(Csv, fs, "/", "", "-d", "ab", "d.tsv"); code != 2 {
		t.Errorf("multi-char delim should exit 2, got %d", code)
	}
	// Malformed CSV is a runtime error.
	if _, _, code := runCmd(Csv, fs, "/", "", "bad.csv"); code != 1 {
		t.Errorf("malformed csv should exit 1, got %d", code)
	}
	// Bad option.
	if _, _, code := runCmd(Csv, fs, "/", "", "-Z"); code != 2 {
		t.Error("bad option should exit 2")
	}
	// Empty input is a clean no-op.
	if out, _, code := runCmd(Csv, seed(map[string]string{"/e.csv": ""}), "/", "", "e.csv"); code != 0 || out != "" {
		t.Errorf("empty input = %q code=%d", out, code)
	}
}

func TestCSVEmptySelector(t *testing.T) {
	fs := seed(map[string]string{"/d.csv": "a,b\n1,2\n"})
	// A selector that resolves to no columns is an error.
	if _, _, code := runCmd(Csv, fs, "/", "", "-c", ",", "d.csv"); code != 2 {
		t.Errorf("empty selector should exit 2, got %d", code)
	}
}

func TestCSVWriteError(t *testing.T) {
	// Build enough rows that the csv.Writer flushes to the sink mid-stream, so a
	// failing writer surfaces as a write error rather than being buffered away.
	var b strings.Builder
	b.WriteString("h\n")
	for range 5000 {
		b.WriteString("row\n")
	}
	fs := seed(map[string]string{"/big.csv": b.String()})

	ec := &ExecContext{
		Ctx:    context.Background(),
		Args:   []string{"csv", "big.csv"},
		Dir:    "/",
		Stdin:  strings.NewReader(""),
		Stdout: &failWriter{budget: 10},
		Stderr: &strings.Builder{},
		FS:     fs,
	}
	err := Csv.Run(ec)
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != 1 {
		t.Errorf("write failure should exit 1, got %v", err)
	}
}

func TestCSVName(t *testing.T) {
	if Csv.Name() != "csv" {
		t.Errorf("name = %q", Csv.Name())
	}
}
