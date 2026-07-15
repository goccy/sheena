package fs

import (
	iofs "io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

// hostFS is an FS backed by a real host directory, confined with os.Root so
// that no operation can escape the mount — not through "..", and not through a
// symbolic link whose target lies outside the root. A plain filepath.Join would
// clamp ".." but still follow a symlink like `root/link -> /etc` straight out of
// the mount; os.Root re-validates every path component (including symlink
// targets) against the root on each syscall, which defeats that escape. When
// readOnly is set, every mutating operation is refused before it reaches the
// host.
type hostFS struct {
	rootPath string
	readOnly bool

	once    sync.Once
	root    *os.Root
	openErr error

	realOnce sync.Once
	realRoot string
	realErr  error
}

// rooted opens — once — the os.Root that confines all access to rootPath. The
// open is lazy so the mount constructors stay infallible; a bad root surfaces
// as an error on first use.
func (h *hostFS) rooted() (*os.Root, error) {
	h.once.Do(func() { h.root, h.openErr = os.OpenRoot(h.rootPath) })
	return h.root, h.openErr
}

// mountRel maps a sandbox path to one relative to the mount root. Clean already
// clamps "..", and os.Root rejects any residual attempt to escape.
func mountRel(name string) string {
	rel := strings.TrimPrefix(Clean(name), "/")
	if rel == "" {
		return "."
	}
	return rel
}

func (h *hostFS) denyWrite(op, name string) error {
	return pathErr(op, name, iofs.ErrPermission)
}

// resolvedRoot returns the mount root with its own symlinks resolved, so a
// resolved child path can be made relative to it. Computed once.
func (h *hostFS) resolvedRoot() (string, error) {
	h.realOnce.Do(func() { h.realRoot, h.realErr = filepath.EvalSymlinks(h.rootPath) })
	return h.realRoot, h.realErr
}

// resolveRel returns name's path relative to the mount root with symbolic links
// resolved and each existing component's real on-disk case, so an access rule —
// and the opaque Access hook — matches a file's true identity rather than the
// spelling used to reach it (e.g. an in-mount symlink `alias -> secret.env`, or
// `SECRET.ENV` on a case-insensitive host). It always returns ok=true for a host
// mount; on any resolution failure it falls back to the requested path. The bool
// identifies the base as host-backed, which also enables case-insensitive glob
// matching as a backstop.
func (h *hostFS) resolveRel(name string) (string, bool) {
	rel := mountRel(name)
	root, err := h.resolvedRoot()
	if err != nil {
		return rel, true
	}
	return h.canonicalCase(symlinkResolvedRel(root, h.rootPath, rel)), true
}

// symlinkResolvedRel resolves rel's symbolic links, falling back to the longest
// existing leading prefix (re-appending the unresolved tail) when the leaf or an
// intermediate component does not exist yet — a `mkdir -p` / create target.
func symlinkResolvedRel(realRoot, rootPath, rel string) string {
	if r, ok := evalRel(realRoot, rootPath, rel); ok {
		return r
	}
	parts := strings.Split(rel, "/")
	for k := len(parts) - 1; k >= 1; k-- {
		if r, ok := evalRel(realRoot, rootPath, strings.Join(parts[:k], "/")); ok {
			return path.Join(r, strings.Join(parts[k:], "/"))
		}
	}
	return rel
}

// canonicalCase rewrites rel so each existing component uses its real on-disk
// name, correcting case on a case-insensitive host. Components that do not exist
// are left as given.
func (h *hostFS) canonicalCase(rel string) string {
	if rel == "" || rel == "." {
		return rel
	}
	root, err := h.rooted()
	if err != nil {
		return rel
	}
	parts := strings.Split(rel, "/")
	for idx := range parts {
		dir := "."
		if idx > 0 {
			dir = strings.Join(parts[:idx], "/")
		}
		realName, ok := caseCorrect(root, dir, parts[idx])
		if !ok {
			break // this and following components don't exist: keep as given
		}
		parts[idx] = realName
	}
	return strings.Join(parts, "/")
}

// caseCorrect returns the real name of the entry in dir equal to name, preferring
// an exact match over a case-insensitive one.
func caseCorrect(root *os.Root, dir, name string) (string, bool) {
	f, err := root.Open(dir)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return "", false
	}
	var folded string
	for _, e := range entries {
		if e.Name() == name {
			return name, true // exact: unchanged on a case-sensitive host
		}
		if strings.EqualFold(e.Name(), name) {
			folded = e.Name()
		}
	}
	if folded != "" {
		return folded, true
	}
	return "", false
}

// evalRel resolves rootPath/rel through symlinks and returns the result as a
// slash path relative to the resolved root realRoot. ok is false if the path
// does not exist or resolves outside the root (which os.Root denies on access).
func evalRel(realRoot, rootPath, rel string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(filepath.Join(rootPath, filepath.FromSlash(rel)))
	if err != nil {
		return "", false
	}
	r, err := filepath.Rel(realRoot, resolved)
	if err != nil {
		return "", false
	}
	r = filepath.ToSlash(r)
	if r == ".." || strings.HasPrefix(r, "../") {
		return "", false
	}
	if r == "." {
		return "", true // the mount root itself
	}
	return r, true
}

func (h *hostFS) Open(name string) (iofs.File, error) {
	root, err := h.rooted()
	if err != nil {
		return nil, err
	}
	return root.Open(mountRel(name))
}

func (h *hostFS) Stat(name string) (iofs.FileInfo, error) {
	root, err := h.rooted()
	if err != nil {
		return nil, err
	}
	return root.Stat(mountRel(name))
}

func (h *hostFS) ReadFile(name string) ([]byte, error) {
	root, err := h.rooted()
	if err != nil {
		return nil, err
	}
	return root.ReadFile(mountRel(name))
}

func (h *hostFS) ReadDir(name string) ([]iofs.DirEntry, error) {
	root, err := h.rooted()
	if err != nil {
		return nil, err
	}
	f, err := root.Open(mountRel(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return f.ReadDir(-1)
}

func (h *hostFS) OpenFile(name string, flag int, perm iofs.FileMode) (File, error) {
	if h.readOnly && flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
		return nil, h.denyWrite("open", name)
	}
	root, err := h.rooted()
	if err != nil {
		return nil, err
	}
	return root.OpenFile(mountRel(name), flag, perm)
}

func (h *hostFS) WriteFile(name string, data []byte, perm iofs.FileMode) error {
	if h.readOnly {
		return h.denyWrite("write", name)
	}
	root, err := h.rooted()
	if err != nil {
		return err
	}
	return root.WriteFile(mountRel(name), data, perm)
}

func (h *hostFS) Mkdir(name string, perm iofs.FileMode) error {
	if h.readOnly {
		return h.denyWrite("mkdir", name)
	}
	root, err := h.rooted()
	if err != nil {
		return err
	}
	return root.Mkdir(mountRel(name), perm)
}

func (h *hostFS) MkdirAll(name string, perm iofs.FileMode) error {
	if h.readOnly {
		return h.denyWrite("mkdir", name)
	}
	root, err := h.rooted()
	if err != nil {
		return err
	}
	return root.MkdirAll(mountRel(name), perm)
}

func (h *hostFS) Remove(name string) error {
	if h.readOnly {
		return h.denyWrite("remove", name)
	}
	root, err := h.rooted()
	if err != nil {
		return err
	}
	return root.Remove(mountRel(name))
}

func (h *hostFS) RemoveAll(name string) error {
	if h.readOnly {
		return h.denyWrite("remove", name)
	}
	root, err := h.rooted()
	if err != nil {
		return err
	}
	return root.RemoveAll(mountRel(name))
}

func (h *hostFS) Rename(oldpath, newpath string) error {
	if h.readOnly {
		return h.denyWrite("rename", oldpath)
	}
	root, err := h.rooted()
	if err != nil {
		return err
	}
	return root.Rename(mountRel(oldpath), mountRel(newpath))
}

// ReadOnlyMount returns a filesystem rooted at the host directory hostPath.
// Reads pass through to the host; every write is refused. Access is confined to
// hostPath even across symbolic links (see hostFS).
func ReadOnlyMount(hostPath string) *Volume {
	return &Volume{base: &hostFS{rootPath: hostPath, readOnly: true}}
}

// ReadWriteMount returns a filesystem rooted at the host directory hostPath.
// Writes go to the host, confined under hostPath even across symbolic links.
func ReadWriteMount(hostPath string) *Volume {
	return &Volume{base: &hostFS{rootPath: hostPath, readOnly: false}}
}

var _ FS = (*hostFS)(nil)
