# sheena × microsoft/agent-framework-go

This example exposes a sheena `Sandbox` as tools to an
[agent-framework-go](https://github.com/microsoft/agent-framework-go) agent.
The whole integration is one small adapter (`adapter.go`): it maps sheena's
SDK-neutral `sheena.Tool` descriptors onto the framework's `tool.FuncTool`
interface, and dispatches every call through the sandbox so the policy (allowed
commands, filesystem confinement, network rules, limits) is enforced for
anything the model asks a tool to do.

## Separate module

This directory is its **own Go module** (`go.mod` here, with
`replace github.com/goccy/sheena => ../..`). That keeps the agent-framework and
OpenAI SDK dependencies out of the root sheena module — the library stays
lightweight for its consumers.

## Run it

The adapter is verified offline (no credentials) by the tests:

```sh
go test ./...        # from this directory, or `make example` from the repo root
```

To drive it against a live model, set an OpenAI key and run the binary:

```sh
export OPENAI_API_KEY=sk-...
go run .
```

`main.go` seeds an in-memory CSV, allows the core text tools, and asks the agent
a question it can only answer by running a shell command inside the sandbox.
