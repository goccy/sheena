// Package jq provides the jq command, backed by github.com/itchyny/gojq. It
// lives in its own package so gojq is only compiled and linked into binaries
// that reference jq.Jq.
package jq

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/itchyny/gojq"

	"github.com/goccy/sheena/sh"
)

type jqCmd struct{}

func (jqCmd) Name() string { return "jq" }

type jqOpts struct {
	raw, compact, nullInput, slurp bool
	filter                         string
	files                          []string
}

// Run applies a jq filter to JSON input read from files or stdin. Flags: -r raw
// string output, -c compact output, -n null input, -s slurp all inputs into an
// array.
func (jqCmd) Run(ec *sh.ExecContext) error {
	o, ok := parseJqArgs(ec)
	if !ok {
		return sh.Exit(2)
	}

	query, err := gojq.Parse(o.filter)
	if err != nil {
		return ec.Fail(3, "jq: error: %v\n", err)
	}
	code, err := gojq.Compile(query)
	if err != nil {
		return ec.Fail(3, "jq: error: %v\n", err)
	}

	inputs, exit := jqInputs(ec, o)
	if exit != 0 {
		return sh.Exit(exit)
	}

	status := 0
	for _, in := range inputs {
		iter := code.RunWithContext(ec.Ctx, in)
		for {
			v, ok := iter.Next()
			if !ok {
				break
			}
			if err, ok := v.(error); ok {
				ec.Errorf("jq: error: %v\n", err)
				status = 5
				continue
			}
			if werr := jqEmit(ec, o, v); werr != nil {
				return sh.Exit(5)
			}
		}
	}
	return sh.Exit(status)
}

// jqInputs decodes the JSON input values (or a single null for -n).
func jqInputs(ec *sh.ExecContext, o jqOpts) ([]any, int) {
	if o.nullInput {
		return []any{nil}, 0
	}
	data, exit := ec.ReadInputs("jq", o.files)
	if exit != 0 {
		return nil, exit
	}
	var values []any
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var v any
		if err := dec.Decode(&v); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			ec.Errorf("jq: error: %v\n", err)
			return nil, 2
		}
		values = append(values, v)
	}
	if o.slurp {
		return []any{values}, 0
	}
	return values, 0
}

// jqEmit writes one output value.
func jqEmit(ec *sh.ExecContext, o jqOpts, v any) error {
	if o.raw {
		if s, ok := v.(string); ok {
			_, err := io.WriteString(ec.Stdout, s+"\n")
			return err
		}
	}
	var out []byte
	var err error
	if o.compact {
		out, err = json.Marshal(v)
	} else {
		out, err = json.MarshalIndent(v, "", "  ")
	}
	if err != nil {
		return err
	}
	_, err = ec.Stdout.Write(append(out, '\n'))
	return err
}

func parseJqArgs(ec *sh.ExecContext) (jqOpts, bool) {
	var o jqOpts
	args := ec.Args[1:]
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") && args[i] != "-" {
		for _, c := range args[i][1:] {
			switch c {
			case 'r':
				o.raw = true
			case 'c':
				o.compact = true
			case 'n':
				o.nullInput = true
			case 's':
				o.slurp = true
			case 'e':
				// exit-status flag: accepted but not acted on
			default:
				ec.Errorf("jq: Unknown option -%c\n", c)
				return jqOpts{}, false
			}
		}
		i++
	}
	if i >= len(args) {
		ec.Errorf("jq: no filter given\n")
		return jqOpts{}, false
	}
	o.filter = args[i]
	o.files = args[i+1:]
	return o, true
}

// Jq filters JSON with a jq expression.
var Jq sh.Command = jqCmd{}
