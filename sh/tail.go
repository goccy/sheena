package sh

import (
	"bytes"
	"fmt"
	"io"
)

// Tail implements a subset of tail: print the last -n lines (default 10), or
// the last -c bytes, of each file or of stdin.
type tailCmd struct{}

func (tailCmd) Name() string { return "tail" }

func (tailCmd) Run(ec *ExecContext) error {
	o, err := parseOpts(normalizeCountArgs(ec.Args[1:]), "", "nc")
	if err != nil {
		return ec.Fail(2, "tail: %v\n", err)
	}
	n, sign, byteMode, emsg := headTailCount(o)
	if emsg != "" {
		return ec.Fail(2, "tail: %s\n", emsg)
	}
	fromStart := sign == '+' // tail -n/-c +N: print from line/byte N to the end

	emit := func(r io.Reader) error {
		if byteMode {
			return tailEmitBytes(ec.Stdout, r, n, fromStart)
		}
		sc := newLineScanner(r)
		var lines []string
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		if err := sc.Err(); err != nil {
			return err
		}
		start := 0
		if fromStart {
			// +N is 1-based; +1 means the whole file, +0 is treated as +1.
			start = min(max(n-1, 0), len(lines))
		} else if len(lines) > n {
			start = len(lines) - n
		}
		for _, l := range lines[start:] {
			fmt.Fprintln(ec.Stdout, l)
		}
		return nil
	}

	if len(o.args) == 0 {
		if err := emit(ec.StdinReader()); err != nil {
			return ec.Fail(1, "tail: %v\n", err)
		}
		return nil
	}

	exit := 0
	multi := len(o.args) > 1
	for i, name := range o.args {
		data, err := ec.FS.ReadFile(ec.Resolve(name))
		if err != nil {
			ec.Errorf("tail: cannot open '%s' for reading: %s\n", name, errMsg(err))
			exit = 1
			continue
		}
		if multi {
			if i > 0 {
				fmt.Fprintln(ec.Stdout)
			}
			fmt.Fprintf(ec.Stdout, "==> %s <==\n", name)
		}
		if err := emit(bytes.NewReader(data)); err != nil {
			ec.Errorf("tail: %v\n", err)
			exit = 1
		}
	}
	return Exit(exit)
}

// tailEmitBytes writes the last n bytes of r, or from byte n to the end when
// fromStart is set (tail -c +N, 1-based).
func tailEmitBytes(w io.Writer, r io.Reader, n int, fromStart bool) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	start := 0
	if fromStart {
		start = min(max(n-1, 0), len(data))
	} else if len(data) > n {
		start = len(data) - n
	}
	_, err = w.Write(data[start:])
	return err
}

var Tail Command = tailCmd{}
