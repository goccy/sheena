package sqlite_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
	"github.com/goccy/sheena/sh/sqlite"
)

func run(fsys fs.FS, stdin string, args ...string) (string, string, int) {
	if fsys == nil {
		fsys = fs.Mem()
	}
	var out, errb strings.Builder
	ec := &sh.ExecContext{
		Ctx:    context.Background(),
		Args:   append([]string{"sqlite3"}, args...),
		Dir:    "/",
		Stdin:  strings.NewReader(stdin),
		Stdout: &out,
		Stderr: &errb,
		FS:     fsys,
	}
	err := sqlite.Sqlite.Run(ec)
	code := 0
	var ee *sh.ExitError
	if errors.As(err, &ee) {
		code = ee.Code
	} else if err != nil {
		code = 1
	}
	return out.String(), errb.String(), code
}

func TestSqliteName(t *testing.T) {
	if sqlite.Sqlite.Name() != "sqlite3" {
		t.Fatalf("name = %q", sqlite.Sqlite.Name())
	}
}

// TestSqliteDirPragmaBlocked confirms the deprecated directory pragmas — a host
// path existence/writability oracle — are refused.
func TestSqliteDirPragmaBlocked(t *testing.T) {
	for _, stmt := range []string{
		"PRAGMA temp_store_directory = '/etc'",
		"pragma temp_store_directory='/nonexistent'",
		"PRAGMA data_store_directory = '/tmp'",
	} {
		if _, e, code := run(nil, "", ":memory:", stmt); code == 0 {
			t.Errorf("%q should be refused (stderr=%q)", stmt, e)
		}
	}
	// A normal pragma still works.
	if out, _, code := run(nil, "", ":memory:", "PRAGMA user_version"); code != 0 || !strings.Contains(out, "0") {
		t.Errorf("normal pragma broke: out=%q code=%d", out, code)
	}
}

func TestSqliteTempStoreBlocked(t *testing.T) {
	// temp_store=FILE (or 1/DEFAULT/0) would spill temp/sort data to a real host
	// temp file, escaping the sandbox; only MEMORY is permitted.
	for _, stmt := range []string{
		"PRAGMA temp_store = FILE",
		"pragma temp_store=1",
		"PRAGMA temp_store(FILE)",
		"PRAGMA temp_store = FILE -- MEMORY",
	} {
		if _, e, code := run(nil, "", ":memory:", stmt); code == 0 {
			t.Errorf("%q should be refused (stderr=%q)", stmt, e)
		}
	}
	// MEMORY and a bare read-only query are fine.
	for _, stmt := range []string{"PRAGMA temp_store = MEMORY", "PRAGMA temp_store"} {
		if _, e, code := run(nil, "", ":memory:", stmt); code != 0 {
			t.Errorf("%q should be allowed (stderr=%q)", stmt, e)
		}
	}
}

// TestSqliteAttachBlocked confirms ATTACH DATABASE cannot reach the host
// filesystem: it must fail, and no host file may be created — whether the target
// is an absolute host path or a path relative to the host working directory.
func TestSqliteAttachBlocked(t *testing.T) {
	dir := t.TempDir()
	absTarget := filepath.Join(dir, "escape.db")

	// Absolute host path.
	_, errOut, code := run(nil, "", ":memory:",
		"ATTACH DATABASE '"+absTarget+"' AS e; CREATE TABLE e.t(x); INSERT INTO e.t VALUES('pwned')")
	if code == 0 {
		t.Errorf("ATTACH to an absolute host path should fail, got exit 0 (stderr=%q)", errOut)
	}
	if _, err := os.Stat(absTarget); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ATTACH created a host file at %s (err=%v)", absTarget, err)
	}

	// Relative path (resolves against the host CWD, not the sandbox Dir).
	relName := "sheena_attach_probe.db"
	_ = os.Remove(relName)
	t.Cleanup(func() { _ = os.Remove(relName) })
	if _, _, code := run(nil, "", ":memory:", "ATTACH DATABASE '"+relName+"' AS e; CREATE TABLE e.t(x)"); code == 0 {
		t.Error("ATTACH to a relative host path should fail")
	}
	if _, err := os.Stat(relName); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ATTACH created a host file at ./%s", relName)
	}
}

func TestSqliteInMemory(t *testing.T) {
	sqlText := "CREATE TABLE t(a, b); INSERT INTO t VALUES(1,'x'),(2,'y'); SELECT * FROM t ORDER BY a"
	if out, e, code := run(nil, "", sqlText); code != 0 || out != "1|x\n2|y\n" {
		t.Errorf("query = %q code=%d err=%q", out, code, e)
	}
	// SQL from stdin.
	if out, _, _ := run(nil, "SELECT 1+1"); out != "2\n" {
		t.Errorf("stdin = %q", out)
	}
	// Single SQL operand (heuristic: contains space).
	if out, _, _ := run(nil, "", "SELECT 'hi'"); out != "hi\n" {
		t.Errorf("single operand sql = %q", out)
	}
}

func TestSqliteOutputModes(t *testing.T) {
	sqlText := "CREATE TABLE t(a,b); INSERT INTO t VALUES(1,'x'); SELECT * FROM t"
	if out, _, _ := run(nil, "", "-header", sqlText); out != "a|b\n1|x\n" {
		t.Errorf("header = %q", out)
	}
	if out, _, _ := run(nil, "", "-csv", "-header", sqlText); out != "a,b\n1,x\n" {
		t.Errorf("csv = %q", out)
	}
	if out, _, _ := run(nil, "", "-json", sqlText); !strings.Contains(out, `"a": "1"`) || !strings.Contains(out, `"b": "x"`) {
		t.Errorf("json = %q", out)
	}
}

func TestSqliteFileRoundtrip(t *testing.T) {
	fsys := fs.Mem()
	// Create a new database file (persisted into the sandbox filesystem).
	if _, e, code := run(fsys, "", "data.db", "CREATE TABLE t(x); INSERT INTO t VALUES(10),(20),(30)"); code != 0 {
		t.Fatalf("create: %s", e)
	}
	if _, err := fsys.Stat("/data.db"); err != nil {
		t.Fatalf("db file not written: %v", err)
	}
	// Reopen the file and query it.
	if out, e, code := run(fsys, "", "data.db", "SELECT count(*), sum(x) FROM t"); code != 0 || out != "3|60\n" {
		t.Errorf("reopen = %q code=%d err=%q", out, code, e)
	}
}

func TestSqliteMemoryAndTypes(t *testing.T) {
	// Explicit :memory: database (no file load/save).
	if out, _, _ := run(nil, "", ":memory:", "SELECT 1"); out != "1\n" {
		t.Errorf(":memory: = %q", out)
	}
	// Pre-existing empty file is treated as a fresh database.
	fsys := fs.Mem().Seed(map[string]string{"/e.db": ""})
	if out, _, _ := run(fsys, "", "e.db", "CREATE TABLE t(x); INSERT INTO t VALUES(7); SELECT x FROM t"); out != "7\n" {
		t.Errorf("empty file db = %q", out)
	}
	// NULL and BLOB values exercise every branch of value formatting.
	if out, _, _ := run(nil, "", "SELECT NULL, x'6869'"); out != "|hi\n" {
		t.Errorf("null/blob = %q", out)
	}
}

func TestSqliteErrors(t *testing.T) {
	if _, _, code := run(nil, "", "-Z", "SELECT 1"); code != 2 {
		t.Error("bad option")
	}
	if _, _, code := run(nil, "SELECT * FROM nope"); code != 1 {
		t.Error("sql error")
	}
	// Corrupt db file.
	fsys := fs.Mem().Seed(map[string]string{"/bad.db": "not a sqlite db"})
	if _, _, code := run(fsys, "", "bad.db", "SELECT 1"); code != 1 {
		t.Error("corrupt db")
	}
	// Unreadable db file (load error path).
	if _, _, code := run(fs.Mem().Refuse("secret.db"), "", "secret.db", "SELECT 1"); code != 1 {
		t.Error("unreadable db")
	}
	// Read-only db file (save error path): reads succeed, the write-back fails.
	denied := errors.New("write denied")
	roFS := fs.Mem().Access(func(op fs.Op, path string) error {
		if op == fs.OpWrite && strings.HasSuffix(path, "ro.db") {
			return denied
		}
		return nil
	})
	if _, _, code := run(roFS, "", "ro.db", "CREATE TABLE t(x)"); code != 1 {
		t.Error("save error")
	}
}
