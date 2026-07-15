package sh

import "fmt"

// Rev reverses the characters of each input line.
type revCmd struct{}

func (revCmd) Name() string { return "rev" }

func (revCmd) Run(ec *ExecContext) error {
	data, exit := gatherInput(ec, "rev", ec.Args[1:])
	for _, line := range stringLines(data) {
		runes := []rune(line)
		for i, j := 0, len(runes)-1; i < j; i, j = i+1, j-1 {
			runes[i], runes[j] = runes[j], runes[i]
		}
		fmt.Fprintln(ec.Stdout, string(runes))
	}
	return Exit(exit)
}

var Rev Command = revCmd{}
