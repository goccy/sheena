package fs

import (
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"testing"
)

func TestVolumeMemSeedAndLimits(t *testing.T) {
	v := Mem().Seed(map[string]string{"/a.txt": "hello", "/dir/b.txt": "world"}).
		MaxBytes(100).MaxFileBytes(8)

	if data, err := v.ReadFile("/a.txt"); err != nil || string(data) != "hello" {
		t.Fatalf("read seeded = %q, %v", data, err)
	}
	if info, err := v.Stat("/dir"); err != nil || !info.IsDir() {
		t.Fatalf("stat dir: %v", err)
	}
	// Per-file cap.
	if err := v.WriteFile("/big.txt", []byte("123456789"), 0o644); err == nil {
		t.Error("expected file-size cap")
	}
	// Nop is an empty in-memory volume.
	if _, err := Nop().ReadFile("/x"); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("nop should be empty: %v", err)
	}
}

func TestVolumeRefuseHideAccess(t *testing.T) {
	v := Mem().Seed(map[string]string{"/ok.txt": "x", "/secret.txt": "s", "/keys/id.pem": "k", "/hidden.txt": "h"}).
		Refuse("secret.txt", "*.pem").
		Hide("hidden.txt")

	if _, err := v.ReadFile("/ok.txt"); err != nil {
		t.Errorf("allowed read failed: %v", err)
	}
	if _, err := v.ReadFile("/secret.txt"); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("refuse basename: %v", err)
	}
	if _, err := v.ReadFile("/keys/id.pem"); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("refuse glob: %v", err)
	}
	if _, err := v.Stat("/hidden.txt"); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("hide: %v", err)
	}

	// A directory listing omits hidden entries (they "do not exist") but still
	// shows refused ones (they exist, they are just unreadable).
	entries, err := v.ReadDir("/")
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	if names["hidden.txt"] {
		t.Error("hidden file leaked into directory listing")
	}
	if !names["secret.txt"] || !names["ok.txt"] {
		t.Errorf("refused/allowed files should still list: %v", names)
	}

	// Subtree refuse via /**.
	v2 := Mem().Seed(map[string]string{"/.git/config": "c", "/src/main.go": "m"}).Refuse(".git/**")
	if _, err := v2.ReadFile("/.git/config"); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("subtree refuse: %v", err)
	}
	if _, err := v2.ReadFile("/src/main.go"); err != nil {
		t.Errorf("outside subtree should be allowed: %v", err)
	}

	// Access hook.
	denied := errors.New("nope")
	v3 := Mem().Seed(map[string]string{"/f": "x"}).Access(func(op Op, _ string) error {
		if op == OpWrite {
			return denied
		}
		return nil
	})
	if _, err := v3.ReadFile("/f"); err != nil {
		t.Errorf("access read: %v", err)
	}
	if err := v3.WriteFile("/g", []byte("y"), 0o644); !errors.Is(err, denied) {
		t.Errorf("access write should be denied: %v", err)
	}
}

func TestVolumeRuleSubtreeProtection(t *testing.T) {
	// RemoveAll of an ancestor must not destroy a refused descendant.
	v := Mem().Seed(map[string]string{"/app/config": "SECRET", "/app/readme": "ok"}).Refuse("app/config")
	if err := v.RemoveAll("/app"); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("RemoveAll over a refused child should be denied, got %v", err)
	}
	if _, err := v.Stat("/app/readme"); err != nil {
		t.Errorf("subtree should be intact after a denied RemoveAll: %v", err)
	}

	// Rename of an ancestor must not move a ruled descendant out from under its rule.
	v2 := Mem().Seed(map[string]string{"/app/config": "SECRET"}).Refuse("app/config")
	if err := v2.Rename("/app", "/pub"); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("Rename moving a refused child should be denied, got %v", err)
	}
	if _, err := v2.ReadFile("/pub/config"); err == nil {
		t.Error("refused file must not be reachable at the renamed path")
	}

	// A hidden descendant is protected the same way.
	v3 := Mem().Seed(map[string]string{"/d/secret.txt": "x"}).Hide("secret.txt")
	if err := v3.RemoveAll("/d"); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("RemoveAll over a hidden child should be denied, got %v", err)
	}

	// An unruled subtree removes and renames normally.
	v4 := Mem().Seed(map[string]string{"/x/a": "1", "/x/b": "2"}).Refuse("other")
	if err := v4.RemoveAll("/x"); err != nil {
		t.Errorf("unruled subtree should remove: %v", err)
	}
	v5 := Mem().Seed(map[string]string{"/y/a": "1"}).Refuse("other")
	if err := v5.Rename("/y", "/z"); err != nil {
		t.Errorf("unruled subtree should rename: %v", err)
	}

	// The Access hook also protects descendants against RemoveAll/Rename, even
	// with no Refuse/Hide rules present.
	denied := errors.New("nope")
	v6 := Mem().Seed(map[string]string{"/app/keep.txt": "x"}).Access(func(op Op, p string) error {
		if op == OpWrite && p == "/app/keep.txt" {
			return denied
		}
		return nil
	})
	if err := v6.RemoveAll("/app"); err == nil {
		t.Error("RemoveAll over an Access-denied child should be denied")
	}
	if _, err := v6.Stat("/app/keep.txt"); err != nil {
		t.Errorf("Access-protected child should survive: %v", err)
	}
	if err := v6.Rename("/app", "/moved"); err == nil {
		t.Error("Rename moving an Access-denied child should be denied")
	}
}

func TestVolumeAllFSMethods(t *testing.T) {
	v := Mem()
	if err := v.MkdirAll("/d/e", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := v.Mkdir("/d/f", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := v.WriteFile("/d/a.txt", []byte("A"), 0o644); err != nil {
		t.Fatal(err)
	}
	// OpenFile write then read via Open.
	f, err := v.OpenFile("/d/b.txt", os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("B"))
	_ = f.Close()
	rf, err := v.Open("d/b.txt")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(rf)
	_ = rf.Close()
	if string(data) != "B" {
		t.Errorf("open = %q", data)
	}
	entries, err := v.ReadDir("/d")
	if err != nil || len(entries) != 4 {
		t.Fatalf("readdir = %v (%d), %v", entries, len(entries), err)
	}
	if err := v.Rename("/d/a.txt", "/d/renamed.txt"); err != nil {
		t.Fatal(err)
	}
	if err := v.Remove("/d/renamed.txt"); err != nil {
		t.Fatal(err)
	}
	if err := v.RemoveAll("/d/e"); err != nil {
		t.Fatal(err)
	}
}

func TestOpString(t *testing.T) {
	for op, want := range map[Op]string{OpRead: "open", OpWrite: "write", OpList: "readdir", OpStat: "stat"} {
		if op.String() != want {
			t.Errorf("Op(%d).String() = %q, want %q", op, op.String(), want)
		}
	}
}
