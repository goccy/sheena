package sheena

import (
	"encoding/json"
	"strings"
)

// Tool is an SDK-neutral tool definition. It carries exactly the fields every
// tool-calling SDK needs — a name, a description, and a JSON Schema for the
// input — so callers can hand it to anthropic-sdk-go, openai-go, or any other
// SDK with a few lines of glue and no Sheena-specific adapter.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// Result is the outcome of running a tool. It mirrors just-bash's
// {stdout, stderr, exitCode} shape.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
	IsError  bool
}

// String renders the result for use as tool-result content: stdout, then
// stderr if present.
func (r Result) String() string {
	switch {
	case r.Stdout != "" && r.Stderr != "":
		return r.Stdout + "\n" + strings.TrimRight(r.Stderr, "\n")
	case r.Stderr != "":
		return strings.TrimRight(r.Stderr, "\n")
	default:
		return r.Stdout
	}
}
