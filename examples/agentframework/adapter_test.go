package main

import (
	"context"
	"strings"
	"testing"

	"github.com/goccy/sheena"
	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
	"github.com/microsoft/agent-framework-go/tool"
)

// TestSandboxToolsAdapter verifies the public Sheena API composes with the
// agent-framework tool contract, and that a tool call is really dispatched into
// the sandbox — all without an LLM or network access.
func TestSandboxToolsAdapter(t *testing.T) {
	sb, err := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Cat, sh.Wc}},
		FS:      fs.Mem().Seed(map[string]string{"/a.txt": "x\ny\n"}),
	})
	if err != nil {
		t.Fatalf("new sandbox: %v", err)
	}

	tools := SandboxTools(sb)
	if len(tools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(tools))
	}

	// The adapter must satisfy the framework's richest tool interface so the
	// agent can advertise a schema and invoke it.
	ft, ok := tools[0].(tool.FuncTool)
	if !ok {
		t.Fatalf("adapted tool does not implement tool.FuncTool")
	}
	if ft.Name() != "bash" {
		t.Errorf("Name() = %q, want %q", ft.Name(), "bash")
	}
	if ft.Description() == "" {
		t.Error("Description() is empty")
	}
	if ft.Schema() == nil {
		t.Error("Schema() is nil; the model would have no argument contract")
	}

	// Call must run inside the sandbox: this counts lines in the seeded file.
	out, err := ft.Call(context.Background(), `{"command":"wc -l < /a.txt"}`)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	got, ok := out.(string)
	if !ok {
		t.Fatalf("Call result = %T, want string", out)
	}
	if strings.TrimSpace(got) != "2" {
		t.Errorf("Call output = %q, want %q", got, "2")
	}
}

// TestAdapterEnforcesPolicy confirms the policy still applies through the
// adapter: a command outside the allowlist fails inside the sandbox rather than
// reaching the host.
func TestAdapterEnforcesPolicy(t *testing.T) {
	sb, err := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Cat}},
	})
	if err != nil {
		t.Fatalf("new sandbox: %v", err)
	}
	ft := SandboxTools(sb)[0].(tool.FuncTool)

	out, err := ft.Call(context.Background(), `{"command":"curl http://example.com"}`)
	if err != nil {
		t.Fatalf("Call (dispatch should not error): %v", err)
	}
	if s, _ := out.(string); !strings.Contains(s, "command not found") {
		t.Errorf("expected disallowed command to be rejected, got %q", s)
	}
}
