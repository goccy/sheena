package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/goccy/sheena"
	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
	"github.com/microsoft/agent-framework-go/agent"
	"github.com/microsoft/agent-framework-go/provider/openaiprovider"
	"github.com/openai/openai-go/v3"
)

// main wires a Sheena sandbox into an agent-framework agent and asks a question
// that can only be answered by running a shell command in the sandbox. It needs
// OPENAI_API_KEY in the environment; without it the program prints how to run
// it and exits cleanly (the adapter itself is covered by adapter_test.go, which
// needs no credentials).
func main() {
	if os.Getenv("OPENAI_API_KEY") == "" {
		fmt.Println("set OPENAI_API_KEY to run this example against a live model.")
		fmt.Println("the sheena<->agent-framework adapter is verified offline by `go test ./...`.")
		return
	}

	// A minimal, read-only-ish policy: a handful of text tools over an
	// in-memory filesystem, a wall-clock timeout, and an output cap. The model
	// can compose these into pipelines but cannot touch the host or the network.
	sb, err := sheena.New(sheena.Policy{
		Command: sheena.CommandPolicy{Allow: sh.Core()},
		FS: fs.Mem().Seed(map[string]string{
			"/data/users.csv": "name,team\nalice,platform\nbob,platform\ncarol,growth\n",
		}),
		Limits: sheena.Limits{Timeout: 10 * time.Second, MaxOutputBytes: 64 << 10},
	})
	if err != nil {
		log.Fatalf("new sandbox: %v", err)
	}

	a := openaiprovider.NewAgent(
		openai.NewClient(),
		openaiprovider.AgentConfig{
			Model: "gpt-4o-mini",
			Instructions: "You are a shell assistant. Use the bash tool to inspect " +
				"files under /data and answer questions about them. Prefer running a " +
				"command over guessing.",
			Config: agent.Config{
				Name:  "sheena-shell",
				Tools: SandboxTools(sb),
			},
		},
	)

	resp, err := a.RunText(
		context.Background(),
		"How many people are on the platform team in /data/users.csv?",
	).Collect()
	if err != nil {
		log.Fatalf("run: %v", err)
	}
	fmt.Println(resp.String())
}
