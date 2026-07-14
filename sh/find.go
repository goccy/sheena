package sh

import (
	"fmt"
	iofs "io/fs"
	"path"
	"strings"
)

// Find implements a subset of find: walk one or more starting points and print
// paths, filtered by -name (glob on the base name) and -type f|d.
type findCmd struct{}

func (findCmd) Name() string { return "find" }

func (findCmd) Run(ec *ExecContext) error {
	args := ec.Args[1:]

	var roots []string
	i := 0
	for i < len(args) && !strings.HasPrefix(args[i], "-") {
		roots = append(roots, args[i])
		i++
	}
	if len(roots) == 0 {
		roots = []string{"."}
	}

	var namePat string
	var typ byte
	for i < len(args) {
		switch args[i] {
		case "-name":
			i++
			if i < len(args) {
				namePat = args[i]
			}
		case "-type":
			i++
			if i < len(args) && len(args[i]) > 0 {
				typ = args[i][0]
			}
		default:
			return ec.Fail(1, "find: unknown predicate '%s'\n", args[i])
		}
		i++
	}

	exit := 0
	for _, root := range roots {
		abs := ec.Resolve(root)
		info, err := ec.FS.Stat(abs)
		if err != nil {
			ec.Errorf("find: '%s': %s\n", root, errMsg(err))
			exit = 1
			continue
		}
		findWalk(ec, abs, root, info, namePat, typ)
	}
	return Exit(exit)
}

func findWalk(ec *ExecContext, abs, disp string, info iofs.FileInfo, namePat string, typ byte) {
	if findMatch(disp, info, namePat, typ) {
		fmt.Fprintln(ec.Stdout, disp)
	}
	if !info.IsDir() {
		return
	}
	entries, err := ec.FS.ReadDir(abs)
	if err != nil {
		return
	}
	for _, e := range entries {
		ci, _ := e.Info()
		findWalk(ec, path.Join(abs, e.Name()), joinDisp(disp, e.Name()), ci, namePat, typ)
	}
}

func findMatch(disp string, info iofs.FileInfo, namePat string, typ byte) bool {
	switch typ {
	case 'f':
		if info.IsDir() {
			return false
		}
	case 'd':
		if !info.IsDir() {
			return false
		}
	}
	if namePat != "" {
		ok, _ := path.Match(namePat, path.Base(disp))
		if !ok {
			return false
		}
	}
	return true
}

var Find Command = findCmd{}
