package sh

import (
	"bytes"
	"fmt"
	"io"
)

// Cat implements a subset of cat: concatenate files (or stdin) to stdout, with
// -n to number output lines continuously across files.
type catCmd struct{}

func (catCmd) Name() string { return "cat" }

func (catCmd) Run(ec *ExecContext) error {
	o, err := parseOpts(ec.Args[1:], "n", "")
	if err != nil {
		return ec.Fail(2, "cat: %v\n", err)
	}
	number := o.set['n']
	line := 1

	write := func(r io.Reader) error {
		if !number {
			_, err := io.Copy(ec.Stdout, r)
			return err
		}
		sc := newLineScanner(r)
		for sc.Scan() {
			fmt.Fprintf(ec.Stdout, "%6d\t%s\n", line, sc.Text())
			line++
		}
		return sc.Err()
	}

	if len(o.args) == 0 {
		if err := write(ec.StdinReader()); err != nil {
			return ec.Fail(1, "cat: %v\n", err)
		}
		return nil
	}

	exit := 0
	for _, name := range o.args {
		if name == "-" {
			if err := write(ec.StdinReader()); err != nil {
				ec.Errorf("cat: %v\n", err)
				exit = 1
			}
			continue
		}
		data, err := ec.FS.ReadFile(ec.Resolve(name))
		if err != nil {
			ec.Errorf("cat: %s: %s\n", name, errMsg(err))
			exit = 1
			continue
		}
		if err := write(bytes.NewReader(data)); err != nil {
			ec.Errorf("cat: %v\n", err)
			exit = 1
		}
	}
	return Exit(exit)
}

var Cat Command = catCmd{}
