package fs

import (
	iofs "io/fs"
	"os"
	"path"
	"strings"
)

// Op is the kind of filesystem access, passed to access rules and used in
// error reporting.
type Op int

const (
	OpRead  Op = iota // read a file's contents
	OpWrite           // create, modify, or delete
	OpList            // read a directory
	OpStat            // inspect metadata
)

func (o Op) String() string {
	switch o {
	case OpRead:
		return "open"
	case OpWrite:
		return "write"
	case OpList:
		return "readdir"
	case OpStat:
		return "stat"
	}
	return "open"
}

// Volume is a configurable filesystem: a base filesystem plus optional byte
// limits and path-based access rules. Build one with Nop, Mem, ReadOnlyMount,
// ReadWriteMount, or OverlayMount and refine it with the chained methods. A
// Volume implements FS, so it can be passed anywhere an FS is expected.
type Volume struct {
	base   FS
	mem    *MemFS // non-nil when backed by memory (enables Seed / limits)
	rules  []rule
	access func(op Op, path string) error
}

type ruleKind int

const (
	ruleRefuse ruleKind = iota // deny with a permission error
	ruleHide                   // deny with a not-exist error
)

type rule struct {
	kind  ruleKind
	globs []string
}

// Nop returns an empty in-memory filesystem with no host access. It is the
// default filesystem when a Policy leaves FS unset.
func Nop() *Volume {
	m := NewMemFS()
	return &Volume{base: m, mem: m}
}

// Mem returns an empty in-memory filesystem. Use Seed to populate it.
func Mem() *Volume { return Nop() }

// requireMem guards the methods that only mean something for an in-memory store
// (the sandbox's own memory, or an overlay's in-memory upper layer). Calling
// them on a host-backed mount is a configuration error: silently ignoring the
// cap would give a false sense of safety, so fail loudly instead.
func (v *Volume) requireMem(method string) {
	if v.mem == nil {
		panic("fs: " + method + " is only supported on an in-memory volume " +
			"(Mem/Nop/OverlayMount), not a host mount")
	}
}

// Seed writes an initial set of files (path -> content), creating parent
// directories as needed. It applies to in-memory volumes (including an overlay's
// in-memory upper layer) and panics on a host-backed mount.
func (v *Volume) Seed(files map[string]string) *Volume {
	v.requireMem("Seed")
	for name, content := range files {
		p := Clean(name)
		_ = v.mem.MkdirAll(path.Dir(p), 0o755)
		_ = v.mem.WriteFile(p, []byte(content), 0o644)
	}
	return v
}

// MaxBytes caps the total number of content bytes the (in-memory) filesystem may
// hold. It panics on a host-backed mount, where no such cap can be enforced.
func (v *Volume) MaxBytes(total int64) *Volume {
	v.requireMem("MaxBytes")
	v.mem.limits.MaxTotalBytes = total
	return v
}

// MaxFileBytes caps the size of any single file. It panics on a host-backed
// mount, where no such cap can be enforced.
func (v *Volume) MaxFileBytes(n int64) *Volume {
	v.requireMem("MaxFileBytes")
	v.mem.limits.MaxFileBytes = n
	return v
}

// Refuse denies access to paths matching any of the given globs (a permission
// error is returned). Globs are matched against the path relative to the
// filesystem root; a trailing "/**" matches a whole subtree.
func (v *Volume) Refuse(globs ...string) *Volume {
	v.rules = append(v.rules, rule{kind: ruleRefuse, globs: globs})
	return v
}

// Hide makes paths matching any of the given globs appear not to exist.
func (v *Volume) Hide(globs ...string) *Volume {
	v.rules = append(v.rules, rule{kind: ruleHide, globs: globs})
	return v
}

// Access installs a general per-operation hook. Returning a non-nil error
// denies the operation.
func (v *Volume) Access(fn func(op Op, path string) error) *Volume {
	v.access = fn
	return v
}

// relResolver is implemented by a host-backed base filesystem so the rule layer
// can match a path against its true identity (symlinks resolved) and knows the
// host may be case-insensitive. Without it a Refuse/Hide rule protects only the
// spelling used, so a case variant (".ENV") or an in-mount symlink alias reaches
// the file while the rule does not match.
type relResolver interface {
	resolveRel(name string) (rel string, ok bool)
}

// hostBacked reports whether the base filesystem is host-backed, which is when
// path aliasing (case-insensitive lookups, symlinks) can defeat a name-only
// rule, so matching must fold case.
func (v *Volume) hostBacked() bool {
	_, ok := v.base.(relResolver)
	return ok
}

// ruleRels returns every relative path a rule must be tested against for name:
// the requested path and, on a host mount, its symlink-resolved form. The bool
// reports whether matching should fold case (true for host mounts).
func (v *Volume) ruleRels(name string) (bool, []string) {
	rel := strings.TrimPrefix(Clean(name), "/")
	rels := []string{rel}
	hr, ok := v.base.(relResolver)
	if !ok {
		return false, rels
	}
	if resolved, ok := hr.resolveRel(name); ok {
		rr := strings.TrimPrefix(Clean("/"+resolved), "/")
		if rr != rel {
			rels = append(rels, rr)
		}
	}
	return true, rels
}

// check evaluates the access rules for an operation on name.
func (v *Volume) check(op Op, name string) error {
	if len(v.rules) == 0 && v.access == nil {
		return nil
	}
	// Candidate paths: the requested path and, on a host mount, its
	// symlink-resolved form — so both Refuse/Hide globs and the Access hook see a
	// file's true identity rather than the spelling used to reach it.
	fold, rels := v.ruleRels(name)
	for _, r := range v.rules {
		if !matchAnyRel(r.globs, rels, fold) {
			continue
		}
		if r.kind == ruleHide {
			return pathErr(op.String(), name, iofs.ErrNotExist)
		}
		return pathErr(op.String(), name, iofs.ErrPermission)
	}
	if v.access != nil {
		for _, rel := range rels {
			p := "/" + rel
			if rel == "" {
				p = "/"
			}
			if err := v.access(op, p); err != nil {
				return err
			}
		}
	}
	return nil
}

// matchAnyRel reports whether any candidate path matches any glob.
func matchAnyRel(globs, rels []string, fold bool) bool {
	for _, rel := range rels {
		if matchAnyGlob(globs, rel, fold) {
			return true
		}
	}
	return false
}

// matchAnyGlob reports whether rel matches any glob. A trailing "/**" matches
// the named directory and everything under it; otherwise path.Match is applied
// to both the full relative path and the base name. When fold is set (a host
// mount, possibly case-insensitive) matching is case-insensitive.
func matchAnyGlob(globs []string, rel string, fold bool) bool {
	base := path.Base(rel)
	if fold {
		rel = strings.ToLower(rel)
		base = strings.ToLower(base)
	}
	for _, g := range globs {
		if fold {
			g = strings.ToLower(g)
		}
		if prefix, ok := strings.CutSuffix(g, "/**"); ok {
			if rel == prefix || strings.HasPrefix(rel, prefix+"/") {
				return true
			}
			continue
		}
		if ok, _ := path.Match(g, rel); ok {
			return true
		}
		if ok, _ := path.Match(g, base); ok {
			return true
		}
	}
	return false
}

// FS implementation: each method enforces the access rules, then delegates to
// the base filesystem.

func (v *Volume) Open(name string) (iofs.File, error) {
	if err := v.check(OpRead, name); err != nil {
		return nil, err
	}
	return v.base.Open(name)
}

func (v *Volume) OpenFile(name string, flag int, perm iofs.FileMode) (File, error) {
	op := OpRead
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
		op = OpWrite
	}
	if err := v.check(op, name); err != nil {
		return nil, err
	}
	return v.base.OpenFile(name, flag, perm)
}

func (v *Volume) Stat(name string) (iofs.FileInfo, error) {
	if err := v.check(OpStat, name); err != nil {
		return nil, err
	}
	return v.base.Stat(name)
}

func (v *Volume) ReadDir(name string) ([]iofs.DirEntry, error) {
	if err := v.check(OpList, name); err != nil {
		return nil, err
	}
	entries, err := v.base.ReadDir(name)
	if err != nil {
		return nil, err
	}
	if !v.hasHideRule() {
		return entries, nil // nothing to hide: avoid any per-entry resolution cost
	}
	// Hidden entries "appear not to exist", so they must be omitted from a
	// listing too — otherwise ls would leak a name that Stat/Open deny. Refused
	// entries still appear: they exist, they just cannot be opened.
	dir := strings.TrimPrefix(Clean(name), "/")
	kept := make([]iofs.DirEntry, 0, len(entries))
	for _, e := range entries {
		rel := e.Name()
		if dir != "" {
			rel = dir + "/" + e.Name()
		}
		if v.hidden(rel) {
			continue
		}
		kept = append(kept, e)
	}
	return kept, nil
}

// hasHideRule reports whether any Hide rule is configured.
func (v *Volume) hasHideRule() bool {
	for _, r := range v.rules {
		if r.kind == ruleHide {
			return true
		}
	}
	return false
}

// hidden reports whether rel matches any Hide rule. Like check, it tests the
// symlink-resolved path on a host mount so an alias to a Hidden file is omitted
// from a listing too, not just denied on open.
func (v *Volume) hidden(rel string) bool {
	fold, rels := v.ruleRels("/" + rel)
	for _, r := range v.rules {
		if r.kind == ruleHide && matchAnyRel(r.globs, rels, fold) {
			return true
		}
	}
	return false
}

func (v *Volume) ReadFile(name string) ([]byte, error) {
	if err := v.check(OpRead, name); err != nil {
		return nil, err
	}
	return v.base.ReadFile(name)
}

func (v *Volume) WriteFile(name string, data []byte, perm iofs.FileMode) error {
	if err := v.check(OpWrite, name); err != nil {
		return err
	}
	return v.base.WriteFile(name, data, perm)
}

func (v *Volume) Mkdir(name string, perm iofs.FileMode) error {
	if err := v.check(OpWrite, name); err != nil {
		return err
	}
	return v.base.Mkdir(name, perm)
}

func (v *Volume) MkdirAll(name string, perm iofs.FileMode) error {
	if err := v.check(OpWrite, name); err != nil {
		return err
	}
	return v.base.MkdirAll(name, perm)
}

func (v *Volume) Remove(name string) error {
	if err := v.check(OpWrite, name); err != nil {
		return err
	}
	return v.base.Remove(name)
}

func (v *Volume) RemoveAll(name string) error {
	if err := v.check(OpWrite, name); err != nil {
		return err
	}
	// A recursive remove touches every descendant, so a Refuse/Hide rule on a
	// child must not be defeated by removing an ancestor.
	if v.subtreeRuled(name) {
		return pathErr("remove", name, iofs.ErrPermission)
	}
	return v.base.RemoveAll(name)
}

func (v *Volume) Rename(oldpath, newpath string) error {
	if err := v.check(OpWrite, oldpath); err != nil {
		return err
	}
	if err := v.check(OpWrite, newpath); err != nil {
		return err
	}
	// Renaming a subtree would move a ruled descendant out from under the glob
	// that protects it (e.g. Refuse("app/config") then mv /app /pub), so refuse
	// when the source subtree contains any ruled path.
	if v.subtreeRuled(oldpath) {
		return pathErr("rename", oldpath, iofs.ErrPermission)
	}
	return v.base.Rename(oldpath, newpath)
}

// subtreeRuled reports whether name or any descendant (walked over the base, so
// Hidden entries are still seen) matches a Refuse or Hide rule.
func (v *Volume) subtreeRuled(name string) bool {
	if len(v.rules) == 0 && v.access == nil {
		return false
	}
	root := Clean(name)
	if v.ruledOrDenied(root) {
		return true
	}
	return v.walkRuled(root)
}

func (v *Volume) walkRuled(dir string) bool {
	entries, err := v.base.ReadDir(dir)
	if err != nil {
		return false // not a directory (or unreadable): nothing more to check
	}
	for _, e := range entries {
		child := path.Join(dir, e.Name())
		if v.ruledOrDenied(child) {
			return true
		}
		if e.IsDir() && v.walkRuled(child) {
			return true
		}
	}
	return false
}

// ruledOrDenied reports whether the cleaned path is protected by a Refuse/Hide
// rule or denied by the Access hook. A recursive RemoveAll/Rename mutates, so
// the Access hook is consulted for a write.
func (v *Volume) ruledOrDenied(cleanPath string) bool {
	if v.anyRule(strings.TrimPrefix(cleanPath, "/")) {
		return true
	}
	return v.access != nil && v.access(OpWrite, cleanPath) != nil
}

func (v *Volume) anyRule(rel string) bool {
	fold := v.hostBacked()
	for _, r := range v.rules {
		if matchAnyGlob(r.globs, rel, fold) {
			return true
		}
	}
	return false
}

var _ FS = (*Volume)(nil)
