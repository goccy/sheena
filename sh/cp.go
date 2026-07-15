package sh

import (
	"fmt"
	"path"
	"strings"

	sfs "github.com/goccy/sheena/fs"
)

// Cp implements a subset of cp, with -r/-R to copy directories.
type cpCmd struct{}

func (cpCmd) Name() string { return "cp" }

func (cpCmd) Run(ec *ExecContext) error {
	o, err := parseOpts(ec.Args[1:], "rR", "")
	if err != nil {
		return ec.Fail(2, "cp: %v\n", err)
	}
	recursive := o.set['r'] || o.set['R']

	moves, ferr := resolveMoves(ec, "cp", o.args)
	if ferr != nil {
		return ferr
	}
	exit := 0
	for _, m := range moves {
		if err := copyPath(ec, m.srcAbs, m.targetAbs, recursive); err != nil {
			ec.Errorf("cp: %v\n", err)
			exit = 1
		}
	}
	return Exit(exit)
}

// move is one resolved source→target mapping for cp/mv.
type move struct {
	srcDisp, srcAbs string
	dstDisp         string
	targetAbs       string
}

// resolveMoves validates a "<sources...> <dest>" operand list and resolves each
// source to its target: when the destination is an existing directory, the
// target is dest/basename(src); otherwise it is dest itself. Multiple sources
// require a directory destination. On a usage error it reports via ec and
// returns the error to hand straight back from Run.
func resolveMoves(ec *ExecContext, cmd string, args []string) ([]move, error) {
	if len(args) < 2 {
		return nil, ec.Fail(1, "%s: missing file operand\n", cmd)
	}
	dst := args[len(args)-1]
	srcs := args[:len(args)-1]
	dstAbs := ec.Resolve(dst)
	dstInfo, dstErr := ec.FS.Stat(dstAbs)
	dstIsDir := dstErr == nil && dstInfo.IsDir()
	if len(srcs) > 1 && !dstIsDir {
		return nil, ec.Fail(1, "%s: target '%s' is not a directory\n", cmd, dst)
	}
	moves := make([]move, 0, len(srcs))
	for _, src := range srcs {
		srcAbs := ec.Resolve(src)
		target := dstAbs
		if dstIsDir {
			target = sfs.Clean(path.Join(dstAbs, path.Base(srcAbs)))
		}
		moves = append(moves, move{srcDisp: src, srcAbs: srcAbs, dstDisp: dst, targetAbs: target})
	}
	return moves, nil
}

func copyPath(ec *ExecContext, src, dst string, recursive bool) error {
	info, err := ec.FS.Stat(src)
	if err != nil {
		return fmt.Errorf("cannot stat '%s': %s", src, errMsg(err))
	}
	if info.IsDir() {
		return copyDir(ec, src, dst, recursive)
	}
	data, err := ec.FS.ReadFile(src)
	if err != nil {
		return err
	}
	return ec.FS.WriteFile(dst, data, info.Mode().Perm())
}

func copyDir(ec *ExecContext, src, dst string, recursive bool) error {
	if !recursive {
		return fmt.Errorf("-r not specified; omitting directory '%s'", src)
	}
	// Copying a directory into itself or a descendant would recurse forever (each
	// pass copies the destination back into the tree being walked), so refuse it
	// like GNU cp.
	if isSelfOrDescendant(dst, src) {
		return fmt.Errorf("cannot copy a directory, '%s', into itself, '%s'", src, dst)
	}
	// Walk the tree iteratively with an explicit stack; recursing one frame per
	// directory level would overflow the goroutine stack on a pathologically deep
	// source tree — a fatal runtime throw that recover cannot catch.
	type dir struct{ src, dst string }
	stack := []dir{{src, dst}}
	for len(stack) > 0 {
		d := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if err := ec.FS.MkdirAll(d.dst, 0o755); err != nil {
			return err
		}
		entries, err := ec.FS.ReadDir(d.src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			cs, cd := path.Join(d.src, e.Name()), path.Join(d.dst, e.Name())
			info, err := ec.FS.Stat(cs)
			if err != nil {
				return fmt.Errorf("cannot stat '%s': %s", cs, errMsg(err))
			}
			if info.IsDir() {
				stack = append(stack, dir{cs, cd})
				continue
			}
			data, err := ec.FS.ReadFile(cs)
			if err != nil {
				return err
			}
			if err := ec.FS.WriteFile(cd, data, info.Mode().Perm()); err != nil {
				return err
			}
		}
	}
	return nil
}

// isSelfOrDescendant reports whether p is dir itself or a path nested inside it
// (both are cleaned, rooted paths).
func isSelfOrDescendant(p, dir string) bool {
	p, dir = sfs.Clean(p), sfs.Clean(dir)
	if p == dir || dir == "/" {
		return true
	}
	return strings.HasPrefix(p, dir+"/")
}

var Cp Command = cpCmd{}
