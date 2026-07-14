package sh

import (
	"fmt"
	"strings"
)

// Nl numbers input lines. By default only non-empty lines are numbered (like
// `nl -b t`); -b a numbers every line.
type nlCmd struct{}

func (nlCmd) Name() string { return "nl" }

func (nlCmd) Run(ec *ExecContext) error {
	o, err := parseOpts(ec.Args[1:], "", "b")
	if err != nil {
		return ec.Fail(2, "nl: %v\n", err)
	}
	numberAll := o.vals['b'] == "a"

	data, exit := gatherInput(ec, "nl", o.args)
	n := 0
	for _, line := range stringLines(data) {
		if numberAll || strings.TrimSpace(line) != "" {
			n++
			fmt.Fprintf(ec.Stdout, "%6d\t%s\n", n, line)
			continue
		}
		fmt.Fprintf(ec.Stdout, "       \t%s\n", line)
	}
	return Exit(exit)
}

var Nl Command = nlCmd{}
