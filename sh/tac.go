package sh

import (
	"fmt"
	"slices"
)

// Tac writes input lines in reverse order.
type tacCmd struct{}

func (tacCmd) Name() string { return "tac" }

func (tacCmd) Run(ec *ExecContext) error {
	data, exit := gatherInput(ec, "tac", ec.Args[1:])
	for _, line := range slices.Backward(stringLines(data)) {
		fmt.Fprintln(ec.Stdout, line)
	}
	return Exit(exit)
}

var Tac Command = tacCmd{}
