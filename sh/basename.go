package sh

import (
	"fmt"
	"path"
	"strings"
)

// Basename strips directory and, optionally, a trailing suffix from a path.
// Flags: -a treat every operand as a path, -s SUFFIX strip SUFFIX (implies -a).
type basenameCmd struct{}

func (basenameCmd) Name() string { return "basename" }

func (basenameCmd) Run(ec *ExecContext) error {
	o, err := parseOpts(ec.Args[1:], "a", "s")
	if err != nil {
		return ec.Fail(2, "basename: %v\n", err)
	}
	suffix, hasSuffix := o.vals['s']
	all := o.set['a'] || hasSuffix // -s implies -a
	args := o.args
	if len(args) == 0 {
		return ec.Fail(1, "basename: missing operand\n")
	}

	if all {
		for _, a := range args {
			fmt.Fprintln(ec.Stdout, trimBaseSuffix(path.Base(a), suffix))
		}
		return nil
	}
	// Default form: NAME [SUFFIX].
	if len(args) > 2 {
		return ec.Fail(1, "basename: extra operand '%s'\n", args[2])
	}
	base := path.Base(args[0])
	if len(args) == 2 {
		base = trimBaseSuffix(base, args[1])
	}
	fmt.Fprintln(ec.Stdout, base)
	return nil
}

// trimBaseSuffix removes suffix from base, unless that would empty it or suffix
// is the whole name (matching POSIX basename).
func trimBaseSuffix(base, suffix string) string {
	if suffix != "" && base != suffix && strings.HasSuffix(base, suffix) {
		return strings.TrimSuffix(base, suffix)
	}
	return base
}

var Basename Command = basenameCmd{}
