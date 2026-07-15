// Package yq provides the yq command: jq-style queries over YAML, backed by
// github.com/itchyny/gojq for evaluation and github.com/goccy/go-yaml for YAML
// I/O. It lives in its own package so those dependencies are only compiled and
// linked into binaries that reference yq.Yq.
package yq

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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

	// Reject a document that expands to too many nodes (an anchor/alias bomb)
	// before gojq processing or json emit re-expands the shared references into an
	// exponential, un-cancellable allocation.
	for _, doc := range docs {
		budget := maxYAMLNodes
		if !yamlNodeWithinBudget(doc, &budget) {
			return ec.Fail(2, "yq: error: document expands too many nodes (limit %d)\n", maxYAMLNodes)
		}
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

// maxYAMLFlowDepth bounds flow-collection nesting ("[" and "{"). go-yaml builds
// the whole node tree in its parser before its own decode-depth guard runs, and
// that parser's memory is superlinear in nesting depth, so a deeply nested flow
// document (e.g. "["×100000) exhausts host memory — an uncatchable OOM that no
// timeout or recover can stop. The nesting depth is at most the input length; a
// pre-parse scan bounds it. 1000 is far beyond any real document.
const maxYAMLFlowDepth = 1000

// maxYAMLNodes bounds the expanded node count of a decoded document. YAML
// anchors/aliases decode to SHARED references (cheap), but emitting the document
// (json.Marshal, which is not cancellable) re-expands every shared node per
// reference path, so a tiny "billion laughs" document explodes exponentially. A
// budgeted walk rejects such a document before it is processed or emitted, while
// staying bounded itself (it stops at the budget).
const maxYAMLNodes = 1 << 24

func decodeYAML(data []byte) ([]any, error) {
	if err := checkYAMLFlowDepth(data); err != nil {
		return nil, err
	}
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

// checkYAMLFlowDepth rejects input whose flow-collection nesting exceeds the cap.
// It skips quoted scalars so their literal brackets are neither counted nor able
// to hide structural depth, and clamps at zero so a stray "]" cannot mask a later
// deep nest.
func checkYAMLFlowDepth(data []byte) error {
	depth, maxDepth := 0, 0
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case '"', '\'':
			i = skipQuotedScalar(data, i)
		case '[', '{':
			if depth++; depth > maxDepth {
				maxDepth = depth
			}
		case ']', '}':
			if depth > 0 {
				depth--
			}
		}
	}
	if maxDepth > maxYAMLFlowDepth {
		return fmt.Errorf("input nests flow collections too deeply (%d; limit %d)", maxDepth, maxYAMLFlowDepth)
	}
	return nil
}

// skipQuotedScalar returns the index of the closing quote of the quoted scalar
// starting at data[i] (a '"' or '\”), so a range loop's i++ steps past it.
// A double-quoted scalar honors backslash escapes; a single-quoted one treats ”
// as an escaped quote. An unterminated scalar consumes the rest of the input.
func skipQuotedScalar(data []byte, i int) int {
	q := data[i]
	for i++; i < len(data); i++ {
		switch {
		case q == '"' && data[i] == '\\':
			i++ // skip the escaped character
		case data[i] != q:
			// keep scanning
		case q == '\'' && i+1 < len(data) && data[i+1] == '\'':
			i++ // an escaped '' inside a single-quoted scalar
		default:
			return i
		}
	}
	return len(data) - 1
}

// yamlNodeWithinBudget walks v, decrementing *budget per node, and reports false
// once the budget is exhausted — i.e. the document (after alias expansion) is too
// large to process or emit safely. It follows shared alias references as separate
// nodes, so a "billion laughs" document exhausts the budget quickly; the walk is
// bounded by the budget even on a cyclic structure.
func yamlNodeWithinBudget(v any, budget *int) bool {
	if *budget <= 0 {
		return false
	}
	*budget--
	switch t := v.(type) {
	case map[string]any:
		for _, e := range t {
			if !yamlNodeWithinBudget(e, budget) {
				return false
			}
		}
	case []any:
		for _, e := range t {
			if !yamlNodeWithinBudget(e, budget) {
				return false
			}
		}
	}
	return true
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
