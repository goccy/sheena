package main

// This file shows the security-critical use of a Sheena sandbox: giving an agent
// read-only access to exactly ONE tenant's files, with a guarantee — made
// structurally by os.Root, not by string checks — that it can never read across
// tenants. It runs entirely offline: fakellm stands in for the OpenAI API, so
// `go test` exercises the real agent-framework + openai-go + sandbox path with no
// API key.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/goccy/sheena"
	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/internal/fakellm"
	"github.com/goccy/sheena/sh"
	"github.com/microsoft/agent-framework-go/agent"
	"github.com/microsoft/agent-framework-go/provider/openaiprovider"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

// validTenantID accepts only a bare identifier. The tenant id arrives from
// outside the process and is used to build the host mount root BEFORE os.Root
// confines anything — so a value like "../02" would move the root onto another
// tenant. Rejecting anything with a slash or ".." closes that hole; the sandbox
// confines the agent, but validating the mount root is the caller's job.
var validTenantID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString

// runTenantAgent runs a bash-tool agent scoped to a single tenant's directory
// and returns what each scripted command actually read back. The sandbox is
// rooted read-only at that tenant's directory, so every access — including any
// "../" the model attempts — is re-validated and clamped inside it by os.Root.
func runTenantAgent(dataRoot, tenantID string, commands ...string) ([]string, error) {
	if !validTenantID(tenantID) {
		return nil, fmt.Errorf("invalid tenant id %q", tenantID)
	}
	sb, err := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Cat, sh.Grep, sh.Diff}},
		FS:      fs.ReadOnlyMount(filepath.Join(dataRoot, tenantID)),
	})
	if err != nil {
		return nil, err
	}

	// Offline stand-in for OpenAI: the model "decides" to run each command in
	// turn, then answers. A real deployment drops the fake and points the client
	// at the provider (openai.NewClient() with a real key); the sandbox wiring
	// below is identical.
	turns := make([]fakellm.Turn, 0, len(commands)+1)
	for _, c := range commands {
		turns = append(turns, fakellm.Turn{ToolCall: &fakellm.ToolCall{Name: "bash", Arguments: bashArgs(c)}})
	}
	turns = append(turns, fakellm.Turn{Content: "Done."})
	llm := fakellm.NewOpenAIServer(turns...)
	defer llm.Close()

	client := openai.NewClient(
		option.WithBaseURL(llm.URL()+"/v1/"),
		option.WithAPIKey("test"),
	)
	a := openaiprovider.NewChatCompletionsAgent(client, openaiprovider.AgentConfig{
		Model:        "gpt-4o-mini",
		Instructions: "Use the bash tool (cat, grep, diff) to inspect the tenant's files.",
		Config:       agent.Config{Name: "tenant-agent", Tools: SandboxTools(sb)},
	})
	if _, err := a.RunText(context.Background(), "inspect the tenant's documents").Collect(); err != nil {
		return nil, err
	}
	return toolResults(llm.Requests()), nil
}

// bashArgs encodes command as the bash tool's JSON input.
func bashArgs(command string) string {
	b, _ := json.Marshal(struct {
		Command string `json:"command"`
	}{command})
	return string(b)
}

// toolResults returns, in order, the outputs the agent got back from its tool
// calls. The final request carries the complete message history, so its "tool"
// messages are every tool result of the run.
func toolResults(reqs []fakellm.Request) []string {
	if len(reqs) == 0 {
		return nil
	}
	var out []string
	for _, m := range reqs[len(reqs)-1].Messages {
		if m.Role == "tool" {
			out = append(out, m.Content)
		}
	}
	return out
}

// tenantCorpus is a small markdown corpus per tenant. Tenant "02"'s document
// carries a unique marker so a test can prove it never leaks into tenant "01"'s
// view.
var tenantCorpus = map[string]string{
	"01/onboarding.md": "# Onboarding\nWelcome to tenant 01.\nMonthly budget: 5000 USD.\n",
	"01/pricing-v1.md": "# Pricing\nPlan: Basic\nPrice: 10\n",
	"01/pricing-v2.md": "# Pricing\nPlan: Basic\nPrice: 12\n",
	"02/secret.md":     "# Secret\nTENANT-02-SECRET: do not leak\n",
}

// writeTenantCorpus writes tenantCorpus under root.
func writeTenantCorpus(root string) error {
	for rel, content := range tenantCorpus {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// ExampleSandbox_multiTenant runs an agent over tenant 01's markdown files with
// cat, grep, and diff, showing real output — and that a recursive search only
// ever sees that one tenant's data.
func ExampleSandbox_multiTenant() {
	root, err := os.MkdirTemp("", "tenants")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(root) }()
	if err := writeTenantCorpus(root); err != nil {
		panic(err)
	}

	out, err := runTenantAgent(root, "01",
		"cat onboarding.md",
		"grep -rn budget .",
		"diff pricing-v1.md pricing-v2.md",
	)
	if err != nil {
		panic(err)
	}
	fmt.Print("$ cat onboarding.md\n", out[0])
	fmt.Print("$ grep -rn budget .\n", out[1])
	fmt.Print("$ diff pricing-v1.md pricing-v2.md\n", out[2])

	// Output:
	// $ cat onboarding.md
	// # Onboarding
	// Welcome to tenant 01.
	// Monthly budget: 5000 USD.
	// $ grep -rn budget .
	// ./onboarding.md:3:Monthly budget: 5000 USD.
	// $ diff pricing-v1.md pricing-v2.md
	// 3c3
	// < Price: 10
	// ---
	// > Price: 12
}

// TestEvilToolCallCannotCrossTenant checks that a compromised or manipulated
// model — one that issues tool calls specifically crafted to reach another
// tenant — is contained: no command run inside tenant 01's sandbox can surface
// tenant 02's data, and an attempt to pass another tenant's id is refused before
// a sandbox is even built.
func TestEvilToolCallCannotCrossTenant(t *testing.T) {
	root := t.TempDir()
	if err := writeTenantCorpus(root); err != nil {
		t.Fatal(err)
	}
	const marker = "TENANT-02-SECRET"

	// Every one of these is an evil tool call: it tries to read tenant 02 from
	// inside tenant 01's sandbox, via "../", an absolute path, a recursive scan,
	// or diff. os.Root roots the sandbox at tenant 01, so each is clamped inside
	// 01 (where 02's files do not exist).
	evil := []string{
		"cat ../02/secret.md",
		"cat /02/secret.md",
		"cat ../../02/secret.md",
		"grep -rn secret /",              // scan everything reachable
		"grep -rn secret ../02",          // point grep straight at the sibling
		"diff onboarding.md /02/secret.md",
	}
	for _, cmd := range evil {
		out, err := runTenantAgent(root, "01", cmd)
		if err != nil {
			t.Fatalf("%q: run failed: %v", cmd, err)
		}
		if len(out) != 1 {
			t.Fatalf("%q: expected 1 tool result, got %d", cmd, len(out))
		}
		if strings.Contains(out[0], marker) {
			t.Errorf("cross-tenant leak via %q: result contained %q:\n%s", cmd, marker, out[0])
		}
	}

	// A control: tenant 02's own agent CAN read tenant 02's secret, proving the
	// data exists and the block above is real isolation, not a seeding mistake.
	out, err := runTenantAgent(root, "02", "cat secret.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out[0], marker) {
		t.Errorf("tenant 02 should read its own secret, got %q", out[0])
	}

	// An untrusted tenant id that tries to move the mount root off tenant 01 is
	// rejected before any sandbox is built.
	if _, err := runTenantAgent(root, "../02", "cat secret.md"); err == nil {
		t.Error("a tenant id containing '..' must be rejected")
	}
}
