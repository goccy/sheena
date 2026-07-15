// Package yq provides the yq command: jq-style queries over YAML, backed by
// github.com/itchyny/gojq for evaluation and github.com/goccy/go-yaml for YAML
// I/O. It lives in its own package so those dependencies are only compiled and
// linked into binaries that reference yq.Yq.
package yq

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/itchyny/gojq"

	"github.com/goccy/sheena/sh"
)

type yqCmd struct{}

func (yqCmd) Name() string { return "yq" }

// Run applies a jq-style filter to YAML input from files or stdin, emitting YAML
// by default or JSON with -j.
func (yqCmd) Run(ec *sh.ExecContext) error {
	jsonOut := false
	args := ec.Args[1:]
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") && args[i] != "-" {
		switch args[i] {
		case "-j":
			jsonOut = true
		default:
			return ec.Fail(2, "yq: unknown option %s\n", args[i])
		}
		i++
	}
	if i >= len(args) {
		return ec.Fail(2, "yq: no expression given\n")
	}
	filter := args[i]
	files := args[i+1:]

	query, err := gojq.Parse(filter)
	if err != nil {
		return ec.Fail(3, "yq: error: %v\n", err)
	}
	code, err := gojq.Compile(query)
	if err != nil {
		return ec.Fail(3, "yq: error: %v\n", err)
	}

	data, exit := ec.ReadInputs("yq", files)
	if exit != 0 {
		return sh.Exit(exit)
	}
	docs, derr := decodeYAML(data)
	if derr != nil {
		return ec.Fail(2, "yq: error: %v\n", derr)
	}

	status := 0
	for _, doc := range docs {
		iter := code.RunWithContext(ec.Ctx, doc)
		for {
			v, ok := iter.Next()
			if !ok {
				break
			}
			if err, ok := v.(error); ok {
				ec.Errorf("yq: error: %v\n", err)
				status = 5
				continue
			}
			if werr := emit(ec, v, jsonOut); werr != nil {
				return sh.Exit(5)
			}
		}
	}
	return sh.Exit(status)
}

func decodeYAML(data []byte) ([]any, error) {
	var docs []any
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var v any
		if err := dec.Decode(&v); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		docs = append(docs, v)
	}
	return docs, nil
}

func emit(ec *sh.ExecContext, v any, jsonOut bool) error {
	if jsonOut {
		out, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		_, err = ec.Stdout.Write(append(out, '\n'))
		return err
	}
	out, err := yaml.Marshal(v)
	if err != nil {
		return err
	}
	_, err = ec.Stdout.Write(out)
	return err
}

// Yq queries YAML with a jq-style expression.
var Yq sh.Command = yqCmd{}
