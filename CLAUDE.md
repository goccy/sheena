# Sheena — Project Rules for Claude

Sheena is a lightweight, in-process sandbox for safely executing AI-agent tool
calls on the same host as the agent. See `DESIGN.md` for the full design.

## Development rules

These rules are mandatory for every change in this repository.

### Go version & idioms

- Target **Go 1.25.0** as the base. Any feature available up to and including
  Go 1.25 may be used freely (generics, `io/fs.ReadLinkFS`, etc.).
- Prefer modern idioms. Use **`any`**, never the legacy `interface{}` spelling.
  Use generics where they remove duplication or improve type safety instead of
  falling back to `any` + type assertions.
- `go.mod` declares `go 1.25.0`; keep the golangci-lint `run.go` in sync.

### Testing & coverage

- Every package MUST maintain **≥90% statement coverage**. Add unit tests until
  the threshold is met; do not lower the bar.
- `make test` (runs `go test -race ./...`) and `make cover` (per-package ≥90%
  gate) MUST pass before a change is considered done. Both run in CI (see
  `.github/workflows/ci.yml`), alongside a separate `make lint` job.
- Access-control behavior MUST be verified with Go **example tests**
  (`Example…` with `// Output:` blocks) — e.g. path traversal blocked, network
  denied by default, overlay never writes to the host. These both document the
  API and assert the security guarantees.
- Keep dedicated security tests for escape attempts (`../`, symlink escape,
  absolute paths, SSRF to loopback/link-local, redirect crossing, memory bomb,
  command-count overflow, timeout).

### Benchmarks

- Sheena claims to be a *lightweight* sandbox: many instances, low per-call
  overhead. That claim MUST stay measured, not asserted.
- Keep `Benchmark…` tests for: sandbox construction / mass startup (report
  `allocs/op` and `B/op`, not just ns/op), per-call `ExecBash` overhead on a
  trivial command, and parallel throughput (`b.RunParallel`).
- Run with `make bench` (`go test -run '^$' -bench . -benchmem ./...`). When a
  change may affect hot paths, compare before/after with `benchstat` and do not
  regress startup time or allocations without a stated reason.

### Linting

- `golangci-lint` MUST pass with zero issues. Run it via `make lint`.
- Never disable a linter or add a nolint directive just to make it pass; fix the
  underlying issue. If a suppression is truly warranted, justify it in the diff.

### Dev tool management (`tools.mod`)

- Development-only tools (golangci-lint, gofumpt, …) are recorded in **`tools.mod`**,
  NOT in the root `go.mod`. Keep runtime dependencies out of `tools.mod` and dev
  tools out of `go.mod`.
- Add a dev tool: `go get -tool -modfile=tools.mod <module>@<version>`.
- Run a dev tool: `go tool -modfile=tools.mod <name> …`.
- Run `go mod tidy` for both files (`make tidy`) after dependency changes.

### Code organization

- All filesystem-related code lives in the **`fs`** package.
- All executable commands live under **`tools/`**, **one file per command**
  (from-scratch and library-backed alike). Each command has its own `*_test.go`.
- The public API stays **adapter-free**: usable directly with any AI SDK
  (anthropic-sdk-go, openai-go, …) via `Sandbox.Tools()` + `Sandbox.CallTool()`.
  Do not introduce a required per-SDK adapter layer.
- Prefer **cgo-free** dependencies (e.g. `modernc.org/sqlite`).

### Definition of done

A change is complete only when `make lint`, `make test`, and `make cover` all
pass locally. Do not report completion while any of them fails.
