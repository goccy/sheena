package fs

import (
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Sentinel errors, wrapped in *io/fs.PathError by the operations that return
// them so callers can use errors.Is against the io/fs error values.
var (
	errNotDir       = errors.New("not a directory")
	errIsDir        = errors.New("is a directory")
	errNotEmpty     = errors.New("directory not empty")
	errFileTooLarge = errors.New("file too large")
	errNoSpace      = errors.New("no space left on device")
	errBadFD        = errors.New("bad file descriptor")
	errPathTooDeep  = errors.New("path nested too deeply")
)

// maxPathDepth bounds the number of components in a path that creates its whole
// ancestor chain (mkdir -p / cp -r / tar). The filesystem stores nodes in a flat
// map keyed by full path, so creating N nested directories is inherently O(N^2)
// (each of the N ancestor keys is up to O(N) long to hash and store). A
// pathologically deep path (a crafted tar entry or a huge mkdir -p argument)
// would otherwise let a single call — which continues on a detached goroutine
// past the call's timeout — burn CPU and memory unbounded. 4096 is far beyond any
// real directory nesting (a POSIX PATH_MAX is 4096 *bytes*), so this never limits
// a genuine workload.
const maxPathDepth = 4096

// tooDeep reports whether a cleaned, rooted path nests more than maxPathDepth
// components. Gating every directory-creating operation (mkdir, mkdir -p, and a
// rename that moves a subtree deeper) keeps a whole-FS invariant — no node is
// ever deeper than maxPathDepth — so that recursive tree walkers (cp -r, ls -R,
// find, ...) can never recurse deep enough to overflow the goroutine stack.
func tooDeep(p string) bool { return strings.Count(p, "/") > maxPathDepth }

// defaultMaxFileBytes bounds a single in-memory file when no explicit
// MaxFileBytes is configured: a safety-net backstop that keeps a sparse write (a
// seek to a huge offset followed by a tiny write) from allocating an offset-sized
// buffer and exhausting host memory. It is a ceiling, not the intended limit —
// set MaxFileBytes (and MaxTotalBytes) to the smallest values your workload needs.
const defaultMaxFileBytes = 256 << 20 // 256 MiB

func pathErr(op, p string, err error) error {
	return &iofs.PathError{Op: op, Path: p, Err: err}
}

// memNode is a single file or directory in a MemFS.
type memNode struct {
	mode    iofs.FileMode
	data    []byte
	modTime time.Time
}

func (n *memNode) isDir() bool { return n.mode.IsDir() }

// MemFS is an in-memory FS. It holds nothing on the host, so it is fully
// isolated by construction, and it accounts for the bytes it stores to enforce
// Limits. It is safe for concurrent use.
type MemFS struct {
	mu     sync.RWMutex
	nodes  map[string]*memNode
	limits Limits
	total  int64
	// inFlight is the number of bytes buffered by open write handles that are
	// not yet committed. It is charged against MaxTotalBytes so N concurrent
	// handles cannot each buffer up to MaxFileBytes and blow past the total cap.
	inFlight int64
}

// MemOption configures a MemFS at construction.
type MemOption func(*MemFS)

// WithLimits sets byte limits on the filesystem.
func WithLimits(l Limits) MemOption { return func(m *MemFS) { m.limits = l } }

// WithFiles seeds the filesystem with a path->content map, creating parent
// directories as needed. This mirrors just-bash's `new Bash({ files })`.
func WithFiles(files map[string]string) MemOption {
	return func(m *MemFS) {
		for name, content := range files {
			p := Clean(name)
			_ = m.mkdirAll(path.Dir(p), 0o755)
			m.nodes[p] = &memNode{mode: 0o644, data: []byte(content), modTime: time.Now()}
			m.total += int64(len(content))
		}
	}
}

// NewMemFS creates an empty in-memory filesystem containing only the root
// directory, then applies the given options.
func NewMemFS(opts ...MemOption) *MemFS {
	m := &MemFS{nodes: map[string]*memNode{}}
	m.nodes["/"] = &memNode{mode: iofs.ModeDir | 0o755, modTime: time.Now()}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// mkdirAll creates dir and any missing parents. The caller must hold the lock
// (or hold no references during construction).
func (m *MemFS) mkdirAll(p string, perm iofs.FileMode) error {
	p = Clean(p)
	if n, ok := m.nodes[p]; ok {
		if !n.isDir() {
			return pathErr("mkdir", p, errNotDir)
		}
		return nil
	}
	// Reject a pathologically deep path before creating any node, so a huge
	// mkdir -p / cp -r / tar path cannot drive the O(n^2) chain creation (see
	// maxPathDepth). Counting is a single O(len) pass over the already-cleaned p.
	if tooDeep(p) {
		return pathErr("mkdir", p, errPathTooDeep)
	}
	// Collect p and its ancestors leaf-first, then create them root-first
	// iteratively. Recursing one frame per path segment would overflow the
	// goroutine stack on a pathologically deep path (a crafted tar entry,
	// mkdir -p, or cp -r) — a fatal runtime throw that recover cannot catch.
	chain := []string{p}
	for cur := p; ; {
		parent := path.Dir(cur)
		if parent == cur {
			break
		}
		chain = append(chain, parent)
		cur = parent
	}
	for _, dir := range slices.Backward(chain) {
		if n, ok := m.nodes[dir]; ok {
			if !n.isDir() {
				return pathErr("mkdir", dir, errNotDir)
			}
			continue
		}
		m.nodes[dir] = &memNode{mode: iofs.ModeDir | perm, modTime: time.Now()}
	}
	return nil
}

// readDirLocked returns the direct children of dir. The caller must hold the
// lock.
func (m *MemFS) readDirLocked(dir string) []iofs.DirEntry {
	dir = Clean(dir)
	prefix := dir
	if prefix != "/" {
		prefix += "/"
	}
	var entries []iofs.DirEntry
	for p, n := range m.nodes {
		if p == dir || !strings.HasPrefix(p, prefix) {
			continue
		}
		rest := strings.TrimPrefix(p, prefix)
		if rest == "" || strings.Contains(rest, "/") {
			continue
		}
		entries = append(entries, memDirEntry{memFileInfo{
			name: rest, size: int64(len(n.data)), mode: n.mode, modTime: n.modTime,
		}})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries
}

// Open implements io/fs.FS. It follows io/fs conventions: name must be a valid
// unrooted path ("." is the root), which keeps MemFS usable with fs.WalkDir and
// testing/fstest.
func (m *MemFS) Open(name string) (iofs.File, error) {
	if !iofs.ValidPath(name) {
		return nil, pathErr("open", name, iofs.ErrInvalid)
	}
	target := "/"
	if name != "." {
		target = "/" + name
	}
	return m.OpenFile(target, os.O_RDONLY, 0)
}

// OpenFile opens name with the given flags. name may be rooted or relative to
// the root; it is always cleaned into the namespace.
func (m *MemFS) OpenFile(name string, flag int, perm iofs.FileMode) (File, error) {
	p := Clean(name)
	m.mu.Lock()
	defer m.mu.Unlock()

	n, ok := m.nodes[p]
	if ok && n.isDir() {
		if flag&(os.O_WRONLY|os.O_RDWR) != 0 {
			return nil, pathErr("open", name, errIsDir)
		}
		return &dirFile{name: path.Base(p), entries: m.readDirLocked(p), mode: n.mode, modTime: n.modTime}, nil
	}

	switch {
	case !ok:
		if flag&os.O_CREATE == 0 {
			return nil, pathErr("open", name, iofs.ErrNotExist)
		}
		parent := path.Dir(p)
		if pn, pok := m.nodes[parent]; !pok || !pn.isDir() {
			return nil, pathErr("open", name, iofs.ErrNotExist)
		}
		n = &memNode{mode: perm.Perm(), modTime: time.Now()}
		m.nodes[p] = n
	case flag&(os.O_CREATE|os.O_EXCL) == os.O_CREATE|os.O_EXCL:
		return nil, pathErr("open", name, iofs.ErrExist)
	}

	f := &regFile{m: m, path: p, name: path.Base(p), perm: n.mode, modTime: n.modTime}
	f.readable = flag&os.O_WRONLY == 0
	f.writable = flag&(os.O_WRONLY|os.O_RDWR) != 0
	switch {
	case flag&os.O_TRUNC != 0:
		f.dirty = true
	case flag&os.O_APPEND != 0:
		f.buf = append([]byte(nil), n.data...)
		f.off = int64(len(f.buf))
	default:
		f.buf = append([]byte(nil), n.data...)
	}
	return f, nil
}

// Stat returns file information for name.
func (m *MemFS) Stat(name string) (iofs.FileInfo, error) {
	p := Clean(name)
	m.mu.RLock()
	defer m.mu.RUnlock()
	n, ok := m.nodes[p]
	if !ok {
		return nil, pathErr("stat", name, iofs.ErrNotExist)
	}
	return memFileInfo{name: path.Base(p), size: int64(len(n.data)), mode: n.mode, modTime: n.modTime}, nil
}

// ReadDir lists the directory named by name, sorted by filename.
func (m *MemFS) ReadDir(name string) ([]iofs.DirEntry, error) {
	p := Clean(name)
	m.mu.RLock()
	defer m.mu.RUnlock()
	n, ok := m.nodes[p]
	if !ok {
		return nil, pathErr("open", name, iofs.ErrNotExist)
	}
	if !n.isDir() {
		return nil, pathErr("read", name, errNotDir)
	}
	return m.readDirLocked(p), nil
}

// ReadFile returns the contents of the file named by name.
func (m *MemFS) ReadFile(name string) ([]byte, error) {
	p := Clean(name)
	m.mu.RLock()
	defer m.mu.RUnlock()
	n, ok := m.nodes[p]
	if !ok {
		return nil, pathErr("open", name, iofs.ErrNotExist)
	}
	if n.isDir() {
		return nil, pathErr("read", name, errIsDir)
	}
	return append([]byte(nil), n.data...), nil
}

// WriteFile writes data to name, replacing any existing contents.
func (m *MemFS) WriteFile(name string, data []byte, perm iofs.FileMode) error {
	p := Clean(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	if pn, ok := m.nodes[path.Dir(p)]; !ok || !pn.isDir() {
		return pathErr("open", name, iofs.ErrNotExist)
	}
	var old int64
	if ex, ok := m.nodes[p]; ok {
		if ex.isDir() {
			return pathErr("open", name, errIsDir)
		}
		old = int64(len(ex.data))
	}
	if err := m.checkBytes(p, old, int64(len(data))); err != nil {
		return err
	}
	m.nodes[p] = &memNode{mode: perm.Perm(), data: append([]byte(nil), data...), modTime: time.Now()}
	m.total += int64(len(data)) - old
	return nil
}

// checkBytes verifies that replacing old bytes at p with newLen bytes stays
// within the configured limits, accounting for bytes buffered by other open
// write handles (inFlight). The caller must hold the lock.
func (m *MemFS) checkBytes(p string, old, newLen int64) error {
	if m.limits.MaxFileBytes > 0 && newLen > m.limits.MaxFileBytes {
		return pathErr("write", p, errFileTooLarge)
	}
	if m.limits.MaxTotalBytes > 0 && m.total-old+m.inFlight+newLen > m.limits.MaxTotalBytes {
		return pathErr("write", p, errNoSpace)
	}
	return nil
}

// Mkdir creates a single directory.
func (m *MemFS) Mkdir(name string, perm iofs.FileMode) error {
	p := Clean(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.nodes[p]; ok {
		return pathErr("mkdir", name, iofs.ErrExist)
	}
	// Bound directory depth so a tree built one level at a time (mkdir /a;
	// mkdir /a/a; …) cannot grow deep enough for a recursive walker to overflow.
	if tooDeep(p) {
		return pathErr("mkdir", name, errPathTooDeep)
	}
	if pn, ok := m.nodes[path.Dir(p)]; !ok || !pn.isDir() {
		return pathErr("mkdir", name, iofs.ErrNotExist)
	}
	m.nodes[p] = &memNode{mode: iofs.ModeDir | perm.Perm(), modTime: time.Now()}
	return nil
}

// MkdirAll creates name and any missing parents.
func (m *MemFS) MkdirAll(name string, perm iofs.FileMode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mkdirAll(Clean(name), perm.Perm())
}

// Remove deletes a file or an empty directory.
func (m *MemFS) Remove(name string) error {
	p := Clean(name)
	if p == "/" {
		return pathErr("remove", name, iofs.ErrInvalid)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.nodes[p]
	if !ok {
		return pathErr("remove", name, iofs.ErrNotExist)
	}
	if n.isDir() && len(m.readDirLocked(p)) > 0 {
		return pathErr("remove", name, errNotEmpty)
	}
	m.total -= int64(len(n.data))
	delete(m.nodes, p)
	return nil
}

// RemoveAll deletes name and everything under it. A missing path is not an
// error, matching os.RemoveAll.
func (m *MemFS) RemoveAll(name string) error {
	p := Clean(name)
	if p == "/" {
		return pathErr("remove", name, iofs.ErrInvalid)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prefix := p + "/"
	for k, n := range m.nodes {
		if k == p || strings.HasPrefix(k, prefix) {
			m.total -= int64(len(n.data))
			delete(m.nodes, k)
		}
	}
	return nil
}

// Rename moves oldpath to newpath, moving a directory's whole subtree.
func (m *MemFS) Rename(oldpath, newpath string) error {
	op, np := Clean(oldpath), Clean(newpath)
	// The root is not a movable entry; renaming it (or onto it) would delete the
	// "/" node and brick the filesystem. Remove/RemoveAll reject "/" likewise.
	if op == "/" || np == "/" {
		return pathErr("rename", oldpath, iofs.ErrInvalid)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.nodes[op]
	if !ok {
		return pathErr("rename", oldpath, iofs.ErrNotExist)
	}
	if op == np {
		return nil // renaming to the same path is a no-op, as with os.Rename
	}
	if n.isDir() && strings.HasPrefix(np, op+"/") {
		return pathErr("rename", oldpath, iofs.ErrInvalid) // into a subdir of itself
	}
	if pn, pok := m.nodes[path.Dir(np)]; !pok || !pn.isDir() {
		return pathErr("rename", newpath, iofs.ErrNotExist)
	}
	if ex, ok := m.nodes[np]; ok {
		if ex.isDir() {
			return pathErr("rename", newpath, errIsDir)
		}
		m.total -= int64(len(ex.data))
	}
	if n.isDir() {
		oldPrefix := op + "/"
		// Moving a subtree re-roots every node under np; if np is deeper than op
		// this deepens the whole subtree, so a chain of renames could push nodes
		// past maxPathDepth (and O(n^2) re-keying memory). Reject before mutating
		// if the moved root or its deepest re-keyed child would exceed the cap,
		// keeping the invariant.
		if tooDeep(np) {
			return pathErr("rename", newpath, errPathTooDeep)
		}
		depthDelta := strings.Count(np, "/") - strings.Count(op, "/")
		var keys []string
		for k := range m.nodes {
			if strings.HasPrefix(k, oldPrefix) {
				keys = append(keys, k)
				if strings.Count(k, "/")+depthDelta > maxPathDepth {
					return pathErr("rename", newpath, errPathTooDeep)
				}
			}
		}
		for _, k := range keys {
			m.nodes[np+strings.TrimPrefix(k, op)] = m.nodes[k]
			delete(m.nodes, k)
		}
	}
	m.nodes[np] = n
	delete(m.nodes, op)
	return nil
}

// regFile is an open regular file backed by an in-memory buffer. Writes are
// committed to the filesystem on Close.
type regFile struct {
	m        *MemFS
	path     string
	name     string
	perm     iofs.FileMode
	modTime  time.Time
	buf      []byte
	off      int64
	reserved int64 // bytes this handle has charged against MemFS.inFlight
	readable bool
	writable bool
	dirty    bool
	closed   bool
}

func (f *regFile) Read(p []byte) (int, error) {
	if !f.readable {
		return 0, pathErr("read", f.path, errBadFD)
	}
	if f.off >= int64(len(f.buf)) {
		return 0, io.EOF
	}
	n := copy(p, f.buf[f.off:])
	f.off += int64(n)
	return n, nil
}

func (f *regFile) Write(p []byte) (int, error) {
	if !f.writable {
		return 0, pathErr("write", f.path, errBadFD)
	}
	end := f.off + int64(len(p))
	// A seek to a very large offset (e.g. math.MaxInt64) followed by a write
	// overflows end to a negative value. Left unchecked that both slips past the
	// MaxFileBytes guard below (a negative end is never "too large") and panics
	// with a slice-bounds-out-of-range in the copy at the end of this function —
	// which, on an interpreter-spawned goroutine, no recover can catch. Reject the
	// overflow up front.
	if end < f.off {
		return 0, pathErr("write", f.path, errFileTooLarge)
	}
	// The buffer is grown to end below. MemFS cannot be sparse, so a seek to a huge
	// offset followed by a one-byte write would otherwise allocate an offset-sized
	// buffer — a memory bomb reachable in the default config, where MaxFileBytes is
	// unset. Bound every allocation: honor an explicit MaxFileBytes, else a generous
	// backstop.
	maxFile := f.m.limits.MaxFileBytes
	if maxFile == 0 {
		maxFile = defaultMaxFileBytes
	}
	if end > maxFile {
		return 0, pathErr("write", f.path, errFileTooLarge)
	}
	if err := f.reserve(end); err != nil {
		return 0, err
	}
	if int64(len(f.buf)) < end {
		grown := make([]byte, end)
		copy(grown, f.buf)
		f.buf = grown
	}
	copy(f.buf[f.off:], p)
	f.off = end
	f.dirty = true
	return len(p), nil
}

// reserve charges the growth of this handle's buffer to the filesystem's
// in-flight total, so buffered writes count against MaxTotalBytes before Close.
func (f *regFile) reserve(newLen int64) error {
	if newLen <= f.reserved {
		return nil
	}
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if f.m.limits.MaxTotalBytes > 0 {
		// The committed bytes of this file (freed when this handle commits) must
		// not be counted twice, or overwriting a file would be rejected below the
		// cap. inFlight already includes this handle's current reservation, so
		// subtract it to count only the other handles' buffers.
		var old int64
		if ex, ok := f.m.nodes[f.path]; ok {
			old = int64(len(ex.data))
		}
		projected := f.m.total - old + (f.m.inFlight - f.reserved) + newLen
		if projected > f.m.limits.MaxTotalBytes {
			return pathErr("write", f.path, errNoSpace)
		}
	}
	f.m.inFlight += newLen - f.reserved
	f.reserved = newLen
	return nil
}

func (f *regFile) Seek(offset int64, whence int) (int64, error) {
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = offset
	case io.SeekCurrent:
		abs = f.off + offset
	case io.SeekEnd:
		abs = int64(len(f.buf)) + offset
	default:
		return 0, pathErr("seek", f.path, iofs.ErrInvalid)
	}
	if abs < 0 {
		return 0, pathErr("seek", f.path, iofs.ErrInvalid)
	}
	f.off = abs
	return abs, nil
}

func (f *regFile) Stat() (iofs.FileInfo, error) {
	return memFileInfo{name: f.name, size: int64(len(f.buf)), mode: f.perm, modTime: f.modTime}, nil
}

func (f *regFile) Close() error {
	if f.closed {
		return pathErr("close", f.path, iofs.ErrClosed)
	}
	f.closed = true
	if !f.writable {
		return nil
	}
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	// Release this handle's in-flight reservation; its bytes are about to become
	// committed (counted in total) or dropped.
	f.m.inFlight -= f.reserved
	f.reserved = 0
	if !f.dirty {
		return nil
	}
	var old int64
	if ex, ok := f.m.nodes[f.path]; ok {
		old = int64(len(ex.data))
	}
	if err := f.m.checkBytes(f.path, old, int64(len(f.buf))); err != nil {
		return err
	}
	f.m.nodes[f.path] = &memNode{mode: f.perm, data: f.buf, modTime: time.Now()}
	f.m.total += int64(len(f.buf)) - old
	return nil
}

// dirFile is an open directory. It satisfies io/fs.ReadDirFile and rejects
// read/write/seek like os does for directories.
type dirFile struct {
	name    string
	entries []iofs.DirEntry
	mode    iofs.FileMode
	modTime time.Time
	off     int
}

func (d *dirFile) Read([]byte) (int, error)       { return 0, pathErr("read", d.name, errIsDir) }
func (d *dirFile) Write([]byte) (int, error)      { return 0, pathErr("write", d.name, errIsDir) }
func (d *dirFile) Seek(int64, int) (int64, error) { return 0, pathErr("seek", d.name, errIsDir) }
func (d *dirFile) Close() error                   { return nil }
func (d *dirFile) Stat() (iofs.FileInfo, error) {
	return memFileInfo{name: d.name, mode: d.mode, modTime: d.modTime}, nil
}

func (d *dirFile) ReadDir(n int) ([]iofs.DirEntry, error) {
	if n <= 0 {
		rest := d.entries[d.off:]
		d.off = len(d.entries)
		return rest, nil
	}
	if d.off >= len(d.entries) {
		return nil, io.EOF
	}
	end := min(d.off+n, len(d.entries))
	rest := d.entries[d.off:end]
	d.off = end
	return rest, nil
}

// memFileInfo implements io/fs.FileInfo. name is a base name.
type memFileInfo struct {
	name    string
	size    int64
	mode    iofs.FileMode
	modTime time.Time
}

func (i memFileInfo) Name() string        { return i.name }
func (i memFileInfo) Size() int64         { return i.size }
func (i memFileInfo) Mode() iofs.FileMode { return i.mode }
func (i memFileInfo) ModTime() time.Time  { return i.modTime }
func (i memFileInfo) IsDir() bool         { return i.mode.IsDir() }
func (i memFileInfo) Sys() any            { return nil }

// memDirEntry implements io/fs.DirEntry.
type memDirEntry struct{ info memFileInfo }

func (e memDirEntry) Name() string                 { return e.info.name }
func (e memDirEntry) IsDir() bool                  { return e.info.IsDir() }
func (e memDirEntry) Type() iofs.FileMode          { return e.info.mode.Type() }
func (e memDirEntry) Info() (iofs.FileInfo, error) { return e.info, nil }

// Compile-time interface checks.
var (
	_ FS               = (*MemFS)(nil)
	_ File             = (*regFile)(nil)
	_ iofs.ReadDirFile = (*dirFile)(nil)
)
