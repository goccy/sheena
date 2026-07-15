package sh

import (
	"fmt"
	"path"
)

// Dirname prints the directory portion of each path operand.
type dirnameCmd struct{}

func (dirnameCmd) Name() string { return "dirname" }

func (dirnameCmd) Run(ec *ExecContext) error {
	args := ec.Args[1:]
	if len(args) == 0 {
		return ec.Fail(1, "dirname: missing operand\n")
	}
	for _, arg := range args {
		fmt.Fprintln(ec.Stdout, dirOf(arg))
	}
	return nil
}

// dirOf returns the directory portion of a path following POSIX dirname:
// trailing slashes are stripped before the last component is removed, so
// dirOf("/a/b/") is "/a" whereas path.Dir would return "/a/b".
func dirOf(p string) string {
	for len(p) > 1 && p[len(p)-1] == '/' {
		p = p[:len(p)-1]
	}
	return path.Dir(p)
}

var Dirname Command = dirnameCmd{}
