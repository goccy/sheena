package fs

import (
	iofs "io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
)

// overlayFS is a copy-on-write filesystem: reads fall through to a read-only
// host lower layer, and writes are kept in an in-memory upper layer, so the
// host directory is never modified.
//
// A deleted set (whiteouts) records names removed from the overlay so a lower
// file that was deleted or renamed away does not reappear from the lower layer.
// Writing to a name present only in the lower layer copies its contents up
// first, so an append or in-place edit does not lose the original bytes.
//
// Every public method holds o.mu for the whole composite operation (whiteout
// bookkeeping plus the upper/lower call), so the operations are atomic with
// respect to one another. o.mu is never held while another lock is acquired that
// could, in turn, take o.mu — the upper MemFS and lower hostFS never call back
// into the overlay — so there is no lock-ordering hazard.
type overlayFS struct {
	upper *MemFS
	lower *hostFS

	mu      sync.Mutex
	deleted map[string]bool // whiteouts: names removed from the overlay
}

// --- whiteout bookkeeping (caller holds o.mu) ---

func (o *overlayFS) isWhiteoutLocked(name string) bool { return o.deleted[Clean(name)] }
func (o *overlayFS) markWhiteoutLocked(name string)    { o.deleted[Clean(name)] = true }
func (o *overlayFS) clearWhiteoutLocked(name string)   { delete(o.deleted, Clean(name)) }

// whiteoutSubtreeLocked hides name and every lower-layer descendant, so removing
// a directory does not leave its lower children reachable by name.
func (o *overlayFS) whiteoutSubtreeLocked(name string) {
	root := Clean(name)
	o.markWhiteoutLocked(root)
	var walk func(dir string)
	walk = func(dir string) {
		entries, err := o.lower.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			child := path.Join(dir, e.Name())
			o.markWhiteoutLocked(child)
			if e.IsDir() {
				walk(child)
			}
		}
	}
	walk(root)
}

// inUpper / lowerExists consult the sub-filesystems (their own locks); safe to
// call while holding o.mu.
func (o *overlayFS) inUpper(name string) bool {
	_, err := o.upper.Stat(name)
	return err == nil
}

func (o *overlayFS) lowerExists(name string) bool {
	_, err := o.lower.Stat(name)
	return err == nil
}

// --- reads (caller holds o.mu) ---

func (o *overlayFS) statLocked(name string) (iofs.FileInfo, error) {
	if o.isWhiteoutLocked(name) {
		return nil, pathErr("stat", name, iofs.ErrNotExist)
	}
	if o.inUpper(name) {
		return o.upper.Stat(name)
	}
	return o.lower.Stat(name)
}

func (o *overlayFS) readFileLocked(name string) ([]byte, error) {
	if o.isWhiteoutLocked(name) {
		return nil, pathErr("open", name, iofs.ErrNotExist)
	}
	if o.inUpper(name) {
		return o.upper.ReadFile(name)
	}
	return o.lower.ReadFile(name)
}

func (o *overlayFS) readDirLocked(name string) ([]iofs.DirEntry, error) {
	seen := map[string]iofs.DirEntry{}
	dir := Clean(name)
	lower, lerr := o.lower.ReadDir(name)
	for _, e := range lower {
		if o.isWhiteoutLocked(path.Join(dir, e.Name())) {
			continue // hidden by a whiteout
		}
		seen[e.Name()] = e
	}
	upper, uerr := o.upper.ReadDir(name)
	for _, e := range upper {
		seen[e.Name()] = e // upper shadows lower
	}
	if lerr != nil && uerr != nil {
		return nil, uerr
	}
	out := make([]iofs.DirEntry, 0, len(seen))
	for _, e := range seen {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out, nil
}

func (o *overlayFS) Open(name string) (iofs.File, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.isWhiteoutLocked(name) {
		return nil, pathErr("open", name, iofs.ErrNotExist)
	}
	if o.inUpper(name) {
		return o.upper.Open(name)
	}
	return o.lower.Open(name)
}

func (o *overlayFS) Stat(name string) (iofs.FileInfo, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.statLocked(name)
}

func (o *overlayFS) ReadFile(name string) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.readFileLocked(name)
}

func (o *overlayFS) ReadDir(name string) ([]iofs.DirEntry, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.readDirLocked(name)
}

// --- copy-up (caller holds o.mu) ---

// copyUpParentsLocked ensures the parent directories of name exist in the upper
// layer, clearing any whiteout on them so a directory recreated after deletion
// is visible again.
func (o *overlayFS) copyUpParentsLocked(name string) error {
	dir := path.Dir(Clean(name))
	if err := o.upper.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for d := dir; d != "/" && d != "."; d = path.Dir(d) {
		o.clearWhiteoutLocked(d)
	}
	o.clearWhiteoutLocked("/")
	return nil
}

// copyUpLocked prepares the upper layer for a write to name: it creates the
// parent directories and, unless the open truncates, copies the lower file's
// contents up so an append or partial write preserves the original bytes.
func (o *overlayFS) copyUpLocked(name string, flag int) error {
	if err := o.copyUpParentsLocked(name); err != nil {
		return err
	}
	if flag&os.O_TRUNC != 0 || o.inUpper(name) || o.isWhiteoutLocked(name) || !o.lowerExists(name) {
		return nil
	}
	data, err := o.lower.ReadFile(name)
	if err != nil {
		return err
	}
	return o.upper.WriteFile(name, data, 0o644)
}

// --- writes (caller holds o.mu) ---

func (o *overlayFS) writeFileLocked(name string, data []byte, perm iofs.FileMode) error {
	if err := o.copyUpParentsLocked(name); err != nil {
		return err
	}
	o.clearWhiteoutLocked(name)
	return o.upper.WriteFile(name, data, perm)
}

func (o *overlayFS) mkdirAllLocked(name string, perm iofs.FileMode) error {
	o.clearWhiteoutLocked(name)
	return o.upper.MkdirAll(name, perm)
}

func (o *overlayFS) OpenFile(name string, flag int, perm iofs.FileMode) (File, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) == 0 {
		if o.isWhiteoutLocked(name) {
			return nil, pathErr("open", name, iofs.ErrNotExist)
		}
		if o.inUpper(name) {
			return o.upper.OpenFile(name, flag, perm)
		}
		return o.lower.OpenFile(name, flag, perm)
	}
	if err := o.copyUpLocked(name, flag); err != nil {
		return nil, err
	}
	o.clearWhiteoutLocked(name)
	return o.upper.OpenFile(name, flag, perm)
}

func (o *overlayFS) WriteFile(name string, data []byte, perm iofs.FileMode) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.writeFileLocked(name, data, perm)
}

func (o *overlayFS) Mkdir(name string, perm iofs.FileMode) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.copyUpParentsLocked(name); err != nil {
		return err
	}
	o.clearWhiteoutLocked(name)
	return o.upper.Mkdir(name, perm)
}

func (o *overlayFS) MkdirAll(name string, perm iofs.FileMode) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.mkdirAllLocked(name, perm)
}

func (o *overlayFS) Remove(name string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.isWhiteoutLocked(name) || (!o.inUpper(name) && !o.lowerExists(name)) {
		return pathErr("remove", name, iofs.ErrNotExist)
	}
	// A non-empty directory cannot be removed (like os.Remove / MemFS.Remove);
	// this also covers a directory that exists only in the lower layer.
	if info, err := o.statLocked(name); err == nil && info.IsDir() {
		if entries, derr := o.readDirLocked(name); derr == nil && len(entries) > 0 {
			return pathErr("remove", name, errNotEmpty)
		}
	}
	if o.inUpper(name) {
		if err := o.upper.Remove(name); err != nil {
			return err
		}
	}
	o.whiteoutSubtreeLocked(name)
	return nil
}

func (o *overlayFS) RemoveAll(name string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.upper.RemoveAll(name); err != nil {
		return err
	}
	o.whiteoutSubtreeLocked(name)
	return nil
}

func (o *overlayFS) Rename(oldpath, newpath string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.renameLocked(oldpath, newpath)
}

func (o *overlayFS) renameLocked(oldpath, newpath string) error {
	if Clean(oldpath) == Clean(newpath) {
		if o.isWhiteoutLocked(oldpath) || (!o.inUpper(oldpath) && !o.lowerExists(oldpath)) {
			return pathErr("rename", oldpath, iofs.ErrNotExist)
		}
		return nil // renaming a path onto itself is a no-op
	}
	info, err := o.statLocked(oldpath)
	if err != nil {
		return err
	}
	if info.IsDir() {
		// Refuse moving a directory into its own subtree: renameDirLocked would
		// recreate the destination as a new child of the source and recurse
		// forever (holding o.mu, which would wedge the whole filesystem).
		if old := Clean(oldpath); strings.HasPrefix(Clean(newpath), old+"/") {
			return pathErr("rename", oldpath, iofs.ErrInvalid)
		}
		return o.renameDirLocked(oldpath, newpath)
	}
	data, rerr := o.readFileLocked(oldpath)
	if rerr != nil {
		return rerr
	}
	if werr := o.writeFileLocked(newpath, data, info.Mode().Perm()); werr != nil {
		return werr
	}
	if o.inUpper(oldpath) {
		_ = o.upper.Remove(oldpath)
	}
	o.whiteoutSubtreeLocked(oldpath)
	return nil
}

// renameDirLocked moves a directory by recreating it at newpath and renaming
// each effective entry into it, then hiding the source subtree.
func (o *overlayFS) renameDirLocked(oldpath, newpath string) error {
	if err := o.mkdirAllLocked(newpath, 0o755); err != nil {
		return err
	}
	entries, err := o.readDirLocked(oldpath)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := o.renameLocked(path.Join(oldpath, e.Name()), path.Join(newpath, e.Name())); err != nil {
			return err
		}
	}
	if o.inUpper(oldpath) {
		_ = o.upper.RemoveAll(oldpath)
	}
	o.whiteoutSubtreeLocked(oldpath)
	return nil
}

// OverlayMount returns a copy-on-write filesystem over the host directory
// hostPath: reads fall through to the host, writes are kept in memory, and the
// host is never modified. The in-memory upper layer is exposed as the volume's
// mem store, so MaxBytes/MaxFileBytes/Seed apply to it — bounding how much the
// sandbox can write into memory.
func OverlayMount(hostPath string) *Volume {
	up := NewMemFS()
	over := &overlayFS{
		upper:   up,
		lower:   &hostFS{rootPath: hostPath, readOnly: true},
		deleted: map[string]bool{},
	}
	return &Volume{base: over, mem: up}
}

// resolveRel forwards to the host lower layer so access rules on an overlay
// mount resist the same path-aliasing tricks as a plain host mount.
func (o *overlayFS) resolveRel(name string) (string, bool) { return o.lower.resolveRel(name) }

var _ FS = (*overlayFS)(nil)
