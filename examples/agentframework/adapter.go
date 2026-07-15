// Package main shows how to expose a Sheena Sandbox as tools to
// microsoft/agent-framework-go. The adapter here is the whole integration
// surface: it maps Sheena's SDK-neutral Tool descriptors onto the framework's
// tool.FuncTool interface, so an agent can drive the sandbox with no knowledge
// of Sheena's internals.
//
// This module keeps its own go.mod (see go.mod in this directory) so the
// agent-framework dependency never leaks into the root Sheena module.
package main

import (
	"context"
	"encoding/json"

	"github.com/goccy/sheena"
	"github.com/microsoft/agent-framework-go/tool"
)

// sandboxTool adapts one sheena.Tool to the agent framework's tool.FuncTool
// interface. Every call is dispatched through the sandbox, so the policy
// (allowed commands, filesystem confinement, network rules, limits) is enforced
// for anything the model asks the tool to do.
type sandboxTool struct {
	def sheena.Tool
	sb  *sheena.Sandbox
}

// Compile-time proof that the adapter satisfies the framework's richest tool
// contract. tool.FuncTool embeds tool.Tool, so this is also a valid []tool.Tool
// element.
var _ tool.FuncTool = sandboxTool{}

func (t sandboxTool) Name() string        { return t.def.Name }
func (t sandboxTool) Description() string { return t.def.Description }
func (t sandboxTool) ReturnSchema() any   { return nil }

// Schema returns the tool's JSON Schema as a decoded value. Sheena already
// produces a JSON Schema document; the framework wants it as an `any` it can
// re-encode when advertising the tool to the model.
func (t sandboxTool) Schema() any {
	var s any
	if err := json.Unmarshal(t.def.InputSchema, &s); err != nil {
		return nil
	}
	return s
}

// Call dispatches the model-supplied arguments to the sandbox. A non-nil error
// is reserved for dispatch failures (unknown tool, malformed arguments); a
// command that runs but exits non-zero is a normal result whose combined
// output is handed back to the model so it can react.
func (t sandboxTool) Call(ctx context.Context, args string) (any, error) {
	res, err := t.sb.CallTool(ctx, t.def.Name, json.RawMessage(args))
	if err != nil {
		return nil, err
	}
	return res.String(), nil
}

// SandboxTools adapts every tool the sandbox exposes into framework tools ready
// to hand to agent.Config.Tools.
func SandboxTools(sb *sheena.Sandbox) []tool.Tool {
	defs := sb.Tools()
	tools := make([]tool.Tool, 0, len(defs))
	for _, def := range defs {
		tools = append(tools, sandboxTool{def: def, sb: sb})
	}
	return tools
}
