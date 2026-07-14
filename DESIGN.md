# Sheena — Design & Implementation Plan

> A lightweight, in-process sandbox for safely executing the tool calls that AI
> agents request, on the **same host** as the agent — lighter than a microVM.

## 1. Goals & Design Principles

**Goal**: Provide a Go library that lets an AI agent's requested tool calls run
inside a lightweight in-process sandbox, co-located with the agent, with
enforceable controls over filesystem access, network access, memory usage, and
execution time.

**Design principles**

- **Single virtual resource plane**: bash, python, and user-defined Go tools all
  see the *same* virtual filesystem, the *same* network policy, and the *same*
  limits. This shared plane is the foundation of every sandbox guarantee.
- **Default deny / opt-in**: filesystem defaults to in-memory, network defaults
  to disabled, and only explicitly enabled commands / python are available.
- **cgo-free first**: a security sandbox that pulls in cgo loses portability and
  gains attack surface. Prefer pure-Go dependencies (e.g. `modernc.org/sqlite`).
- **Adapter-free integration**: the public API is directly usable with any Go AI
  SDK (anthropic-sdk-go, openai-go, …) with a few lines of glue. No per-SDK
  adapter package is required to be productive.

## 2. Architecture (layers)

```
┌─────────────────────────────────────────────────────────────┐
│  User's AI SDK  (anthropic-sdk-go / openai-go / custom)       │
│    ↑ Tools() []Tool (name+desc+JSON Schema)   ↓ CallTool()    │  ← adapter-free glue
├─────────────────────────────────────────────────────────────┤
│  Sandbox (holds Policy):  Tools / CallTool / ExecBash / Python│
├───────────────┬───────────────┬───────────────┬──────────────┤
│  bash engine  │  python       │  netpolicy    │  limits       │
│ (mvdan interp)│ (go-python)   │ (allow/SSRF)  │ (counters,    │
│  + handlers   │  wasm CPython │               │  timeout,mem) │
├───────────────┴───────────────┴───────────────┴──────────────┤
│  tools/  (one file per command: coreutils, text, data, net)   │
├─────────────────────────────────────────────────────────────┤
│  fs.FS  —  MemFS(default) / OverlayFS(CoW) / RWFS(workspace)   │  ← shared by all
└─────────────────────────────────────────────────────────────┘
```

## 3. Repository layout

```
sheena/
  go.mod                 module github.com/goccy/sheena  (runtime deps only)
  tools.mod              dev-only tools (golangci-lint, gofumpt, …) — see §14
  Makefile               lint / test / cover / fmt / tidy / tools
  .golangci.yml          linter configuration

  sheena.go              Sandbox, New(Policy), Tools(), CallTool, ExecBash, Result
  policy.go              Policy (Command / FS / Network / Limits), CommandPolicy, Limits
  tool.go                Tool descriptor (Name/Description/InputSchema) — SDK-neutral

  fs/                    filesystem: io/fs-compatible FS + builders
    fs.go                FS interface (write-capable io/fs extension), Limits
    memfs.go             MemFS (in-memory, byte accounting)
    builder.go           Volume + Nop/Mem + chained Refuse/Hide/MaxBytes/Access
    hostfs.go            ReadOnlyMount / ReadWriteMount (real host directory)
    overlay.go           OverlayMount (copy-on-write over a host dir)
    path.go              cwd-relative normalization + confinement

  net/                   net.Access builder (Deny/Allow + Port/Method/Header/… chain)

  sh/                    the sandboxed shell: engine + built-in commands
    engine.go            interp wiring (exec/open/stat/readdir handlers), ExitCode
    command.go           Command, ExecContext (+ Resolve/Errorf/ReadStdin/ReadInputs)
    registry.go          Registry, Core() (all built-ins)
    cat.go grep.go sed.go sort.go … gzip.go tar.go   (one file per command)
                         each: unexported struct + `var sh.Cat Command = catCmd{}`
    awk/                 goawk-backed awk (isolated sub-package)
    jq/ yq/ sqlite/      external-dep commands, one sub-package each
    python/              go-python integration
```

Two structural rules make selection type-safe and binaries small:

- **Commands are package-level values** (`var sh.Cat Command = catCmd{}`). Callers
  opt in by listing the values they want in `Policy.Command.Allow`; commands that
  are never referenced are removed by the linker's dead-code elimination. `New`
  does not auto-register anything.
- **Each external dependency lives in its own sub-package** (`sh/awk`, `sh/jq`,
  `sh/python`, …). A build that never imports `sh/python` never compiles or links
  go-python — verified in CI with `go list -deps` (see `deps_test.go`). This is
  stronger than relying on DCE, which still compiles the dependency.

Naming note: `sh` is the shell (engine + commands); the SDK-facing **`Tool`**
(what the LLM calls: `bash`, later `python`) lives at the root package. The
built-ins are *commands*, matching agent-SDK terminology where "tool" is reserved
for what the model invokes via a tool call.

## 4. Policy (opt-in configuration)

`Policy` is four domains. Its zero value is a safe default: no commands, an empty
in-memory filesystem, no network, no limits.

```go
type Policy struct {
    Command CommandPolicy // what may run + its execution environment
    FS      fs.FS         // filesystem (nil => fs.Nop(), empty in-memory)
    Network *net.Access   // network policy (nil => net.Deny(), all denied)
    Limits  Limits        // Timeout, MaxCommandCount, MaxOutputBytes
}

type CommandPolicy struct {
    Allow   []sh.Command      // opt-in commands (empty => default-deny; DCE-friendly)
    Env     map[string]string // isolated env (host environ never leaked)
    WorkDir string            // initial cwd (default "/")
}
```

Configuration values come from small builder packages rather than large config
structs (the value *is* the config, like `os.DirFS`):

```go
sb, _ := sheena.New(sheena.Policy{
    Command: sheena.CommandPolicy{Allow: []sh.Command{sh.Cat, sh.Grep, jq.Jq}},
    FS:      fs.ReadOnlyMount("/repo").Refuse(".env", "*.pem"),
    Network: net.Allow("api.example.com").Port(443).Header("Authorization", "Bearer "+tok),
})
```

- **`Command.Allow`** is the opt-in command set; unreferenced commands are DCE'd.
- **`FS`** is any `fs.FS`; `fs` provides `Nop/Mem/ReadOnlyMount/ReadWriteMount/
  OverlayMount` plus a fluent `.Seed/.Refuse/.Hide/.MaxBytes/.Access` chain.
  Filesystem state persists across `ExecBash` calls on the same `Sandbox`.
- **`Network`** is a `*net.Access`; `net` provides `Deny/Allow` plus a
  `.Port/.Method/.Header/.AllowPrivateIP/.Dial` chain. Denied by default.
- **`Limits`** bounds a single call (timeout, command-count, output-byte, and
  wasm-memory caps).

## 5. Filesystem (`fs` package) — the critical shared foundation

All filesystem-related code lives in the `fs` package.

- **`fs.FS` is compatible with the standard `io/fs.FS`.** It embeds `io/fs.FS`
  (so it composes with `fs.WalkDir`, `fs.ReadFile`, `http.FS`, and
  `testing/fstest.TestFS` for free) and layers write operations on top. It also
  satisfies the standard read extension interfaces (`fs.StatFS`, `fs.ReadDirFS`,
  `fs.ReadFileFS`, and — on Go 1.25+ — `fs.ReadLinkFS`).

  ```go
  package fs

  import (
      "io"
      iofs "io/fs"
  )

  // FS is a write-capable filesystem that is ALSO a standard io/fs.FS.
  type FS interface {
      iofs.FS        // Open(name) (iofs.File, error) — read side is drop-in io/fs

      // Standard read extensions (kept in sync with io/fs interfaces):
      Stat(name string) (iofs.FileInfo, error)         // io/fs.StatFS
      Lstat(name string) (iofs.FileInfo, error)        // io/fs.ReadLinkFS (Go 1.25)
      ReadLink(name string) (string, error)            // io/fs.ReadLinkFS (Go 1.25)
      ReadDir(name string) ([]iofs.DirEntry, error)    // io/fs.ReadDirFS
      ReadFile(name string) ([]byte, error)            // io/fs.ReadFileFS

      // Write extensions (not part of io/fs):
      OpenFile(name string, flag int, perm iofs.FileMode) (File, error)
      Mkdir(name string, perm iofs.FileMode) error
      MkdirAll(name string, perm iofs.FileMode) error
      Remove(name string) error
      RemoveAll(name string) error
      Rename(oldpath, newpath string) error
      Symlink(oldname, newname string) error
      WriteFile(name string, data []byte, perm iofs.FileMode) error
  }

  // File's read side matches io/fs.File; writes/seek are additive.
  type File interface {
      iofs.File   // Stat() / Read() / Close()
      io.Writer
      io.Seeker
  }
  ```

  Benefits: any read-only consumer can take a plain `io/fs.FS`; we validate
  implementations with `testing/fstest.TestFS`; and the go-python `Config.FS`
  adapter is trivial since both sides are `io/fs`-based.
- Implementations:
  - **MemFS (default)**: fully in-memory, never touches the host. Byte accounting
    enforces `MaxTotalBytes`.
  - **OverlayFS (opt-in)**: copy-on-write over a given host dir. Reads fall
    through to the lower layer, writes go to an in-memory upper layer. No host
    contamination.
  - **RWFS (opt-in)**: real writes into a given workspace dir, with `chroot`-like
    path confinement.
- **Path confinement** (`fs/path.go`): every path is normalized against cwd and
  `..` / absolute paths / symlinks are clamped inside the root. Traversal and
  symlink-escape are prevented uniformly at the `fs` layer.
- **Sharing with go-python**: an adapter from `fs.FS` to go-python's `Config.FS`
  so bash and python see the same files (single source of truth). Fallback if the
  adapter does not line up: separate instances seeded identically.

## 6. bash engine (mvdan interp integration)

Decision (confirmed): **parse with `syntax`, execute with `interp.Runner`, and
sandbox via handlers.** Reuse pipes / redirects / subshells / variable expansion
/ control flow / globbing from interp to minimize reimplementation cost.

- `interp.ExecHandlers(mw)`: dispatch external commands (`cat`, etc.) to the
  **`tools` Registry**. If not registered → `command not found` (never fall back
  to the host PATH).
- `interp.OpenHandler`: route redirect file opens **through `fs`**.
- `interp.StatHandler` / `interp.ReadDirHandler2`: route `cd` / test / glob
  through `fs`.
- `interp.CallHandler`: fires on every CallExpr → increment the **command
  counter** and abort when `MaxCommandCount` is exceeded (fork-bomb / infinite
  loop guard).
- `interp.Env`: supply the **isolated env from policy** via `expand.Environ`, not
  `os.Environ()`.
- `interp.StdIO` + `Dir`: the sandbox controls stdin/out/err and cwd.
- **timeout**: pass a deadline ctx to `Runner.Run(ctx, ...)`; wall-clock as a
  backstop.
- interp's built-ins (cd/echo/export/printf/pwd/read/true/false/set/unset/exit/
  alias) are used as-is. coreutils-style commands are implemented in `tools/`.

`ExecContext` and `Command` (in `tools/command.go`):

```go
type ExecContext struct {
    Ctx    context.Context
    Args   []string
    Env    expand.Environ
    Dir    string
    Stdin  io.Reader; Stdout, Stderr io.Writer
    FS     fs.FS
    Net    netpolicy.Client   // non-nil only when network is enabled
    Limits *limits.Budget
}
type Command interface { Run(ec *ExecContext) error }
```

## 7. Command implementation strategy (all under `tools/`, one file per tool)

**From scratch (straightforward over `fs` + streams)**

- File: `cat cp ls mkdir mv rm rmdir touch stat ln readlink tree file split du`
- Text: `head tail wc cut tr rev tac nl paste join comm fold expand unexpand
  column printf echo base64 od strings md5sum sha1sum sha256sum uniq sort tee`
- Nav/env: `basename dirname pwd env printenv find seq date sleep expr which
  whoami hostname` (many overlap with interp built-ins; implement only what is
  not provided)
- grep/egrep/fgrep: `regexp`-based. rg: extend the grep implementation with
  recursive traversal.

**Library-backed (reimplementing is impractical)**

- `awk` → **github.com/benhoyt/goawk** (mature, pure-Go)
- `jq` → **github.com/itchyny/gojq**
- `yq` → **github.com/mikefarah/yq/v4** used as a library (its API is CLI-oriented;
  if too heavy, replace with `gojq + goccy/go-yaml` for YAML/XML/TOML conversion)
- `sqlite3` → **modernc.org/sqlite** (cgo-free is required)
- `sed` → subset from scratch or `github.com/rwtodd/Go.Sed` (to be evaluated)
- `diff` → `github.com/hexops/gotextdiff` or similar
- `xan` (CSV) → subset with `encoding/csv`
- Archive: `gzip/gunzip/zcat` = `compress/gzip`; `tar` = `archive/tar`
- Net: `curl` = `*http.Client` over netpolicy; `html-to-markdown` =
  **github.com/JohannesKaufmann/html-to-markdown/v2**
- `js-exec` (optional / deferred) → `github.com/dop251/goja`

Every tool — from-scratch or library-backed — is a `tools.Command` in its own
file, registered into a group, and covered by its own `*_test.go`.

## 8. Network control (`netpolicy`)

- Default deny. Only when enabled do curl / html-to-markdown / (python net) use it.
- host / URL-prefix allowlist, method restrictions (default GET/HEAD),
  **redirect blocking** (prevent cross-host credential leakage), **private/
  loopback IP rejection** (SSRF guard — inspect the resolved IP in
  `DialContext`), secrets supplied by header injection at the fetch boundary
  (never exposed in command arguments).
- Wire go-python's `Dial` / `Resolve` / `NetAccess` to the same netpolicy so
  python obeys the same rules.

## 9. Resource limits (`limits`)

- **timeout**: ctx-driven on all paths. python uses go-python `Interrupt` to
  raise `KeyboardInterrupt`.
- **command count**: counted in interp `CallHandler`.
- **output / file size**: wrap each command's writer/reader with a measuring
  writer for `MaxOutputBytes`; enforce `MaxTotalBytes` / `MaxFileBytes` in `fs`.
- **memory**: python is strictly capped by go-python `MaxMemoryBytes` (wasm
  linear memory). **Pure-Go commands have no per-goroutine memory cap in Go**, so
  v1 constrains them pragmatically via input/output size limits + timeout. When a
  hard cap is required: an optional mode that runs the sandbox out-of-process with
  `rlimit`/`cgroups` (see §12). This limitation is stated explicitly.

## 10. AI SDK integration — adapter-free by design

The public surface is intentionally the minimum that any tool-calling SDK needs:
**a list of tool definitions** and **a single dispatch entry point**. No per-SDK
adapter package is required.

```go
// tool.go — SDK-neutral descriptor
type Tool struct {
    Name        string
    Description string          // auto-lists enabled commands for the bash tool
    InputSchema json.RawMessage // standard JSON Schema (accepted by both SDKs)
}

func (s *Sandbox) Tools() []Tool
func (s *Sandbox) CallTool(ctx context.Context, name string, input json.RawMessage) (Result, error)

// Direct bash execution (mirrors just-bash `bash.exec(cmd) -> {stdout,stderr,exitCode}`).
func (s *Sandbox) ExecBash(ctx context.Context, command string) (Result, error)

type Result struct { Stdout, Stderr string; ExitCode int; IsError bool }
func (r Result) String() string   // convenience for tool_result content
```

Optional call hooks (borrowed from just-bash's `onBeforeBashCall` /
`onAfterBashCall`) let callers observe/deny/annotate tool calls without an
adapter: `New(policy, sheena.WithBeforeCall(fn), sheena.WithAfterCall(fn))`. The
`bash` tool's `Description` can be extended with caller instructions
(`WithExtraInstructions`), mirroring just-bash's `extraInstructions`.

- Standard tools: **`bash`** (execute a command string; `Description` auto-lists
  enabled commands), **`python`** (when enabled), plus registered user tools.
- Because `Tool` carries exactly `{name, description, JSON schema}` — the shape
  both anthropic-sdk-go and openai-go require — the caller builds the SDK's tool
  param inline and dispatches with `CallTool`. Glue is a few lines:

```go
// Anthropic — no adapter package needed
for _, t := range sb.Tools() {
    params = append(params, anthropic.ToolParam{
        Name: t.Name, Description: anthropic.String(t.Description),
        InputSchema: unmarshalSchema(t.InputSchema),
    })
}
// in the tool_use callback:
res, _ := sb.CallTool(ctx, block.Name, block.Input)
// append res.String() as a tool_result

// OpenAI — same three fields, same CallTool dispatch
```

- Optional convenience helpers (e.g. a `Tools()`→SDK-type one-liner) may be added
  later as *pure conveniences*, never as a required layer. The core stays
  adapter-free.

## 11. Constraining user-defined tools — the central design point

The most important use case: a user writes an arbitrary Go tool and runs it in
their SDK tool-call callback, and Sheena's policy applies to it **automatically**.

**Core idea — hand out policy-bound standard primitives.** After a `Policy` is
applied, the sandbox exposes a single `Resource` accessor bundling handles shaped
like the Go standard library, each already carrying the policy. The user's tool
just *uses* them and inherits every restriction; no Sheena-specific wrapper types
are forced on the tool's logic.

```go
// One entry point; returns the policy-bound resource bundle.
func (s *Sandbox) Resources() Resource

// Resource groups the constrained primitives. Keeping it an interface (not bare
// Sandbox methods) lets us hand the same bundle to registered tools and to
// bring-your-own callbacks, and swap the backing implementation (e.g. a fake in
// tests) without changing tool code.
type Resource interface {
    FS() fs.FS                                       // io/fs-compatible, path-confined, byte-accounted
    Dialer() *net.Dialer                             // Control hook enforces allowlist + SSRF
    HTTPClient() *http.Client                        // Transport=Dialer; redirect-block; method allow; body cap; header inject
    Context(parent context.Context) context.Context  // deadline + cancel from Limits.Timeout
}
```

Usage: `res := sb.Resources(); f, _ := res.FS().Open("data.json")`.

Why each one enforces itself with no cooperation beyond "use this handle":

- **`fs.FS`** — a plain `io/fs.FS` (§5). Any code that accepts `io/fs.FS` is
  confined to the vfs; writes go through the write-extension and are bounded by
  `MaxTotalBytes`/`MaxFileBytes`; the readers we return are size-limited so an
  `io.ReadAll` of a sandbox file cannot balloon memory (it errors past the cap).
- **`*net.Dialer`** — set `Dialer.Control`, which runs **after DNS resolution
  with the concrete dial IP**, to reject loopback/link-local/private/
  non-allowlisted addresses. Because it inspects the *actual* connected IP, it
  defeats DNS-rebinding, not just hostname allowlisting. If network is disabled,
  `Control` denies everything.
- **`*http.Client`** — pre-wired: `Transport.DialContext` = our dialer,
  `CheckRedirect` blocks cross-host redirects, a `RoundTripper` enforces the
  method allowlist and injects secrets as headers at the boundary, and response
  bodies are wrapped with a `MaxBytesReader`-style cap. The user just calls
  `client.Do(req)`.
- **`context.Context`** — carries the timeout/cancel; passing it into their I/O
  makes cancellation and deadlines automatic.

**Two ways to run a user tool, same guarantees:**

1. **Registered tool** — `tools.Func(name, fn)` (mirrors just-bash
   `defineCommand`) or a typed tool; Sheena invokes it with a `ToolContext` that
   embeds the same `Resource` bundle (`tc.Resources().FS()` etc.). Also
   registered into the `tools` Registry so **bash scripts can call it** — exactly
   just-bash's `executor-tools` model (`createExecutor({ tools })` + `invokeTool`,
   sandboxed code calling `tools.foo(...)`). `ExecContext.{Stdin, FS, Dir}` maps
   1:1 to just-bash's `ctx.{stdin, fs, cwd}`.
2. **Bring-your-own callback** (the pattern to make effortless) — in the SDK
   tool-call handler the user writes ordinary Go but takes the bundle from the
   sandbox: `res := sb.Resources()`, then `res.FS()` / `res.HTTPClient()` /
   `res.Context(ctx)`. Using them ⇒ constrained automatically; reaching for raw
   `os`/`net` ⇒ unconstrained. The
   contract is enforceable mechanically: enable `depguard` (§15) scoped to the
   user's tool package to ban direct `os`/`net`/`net/http` imports so the only
   way out is the sandbox handles.

**Memory capping for user tools — explicitly out of scope (by design).** What we
*do* provide: timeout/cancellation via `Resource.Context`, and — because the tool
pulls data through the handed-out `fs.FS`/`*http.Client` — size-bounded inputs
(size-limited readers, vfs and HTTP body caps) that incidentally curb the most
common memory-amplification path ("load a giant file / URL into RAM"). What we do
**not** attempt: capping the memory a user tool's own Go code allocates.

The rationale is honesty over false safety. Go has no per-goroutine/per-call heap
cap; `debug.SetMemoryLimit` is process-global; and the only mechanisms that give a
true ceiling (wasm linear-memory cap, or out-of-process `rlimit`/cgroup) impose
serialization/spawn cost that defeats Sheena's lightweight, mass-startup goal —
while still not capping arbitrary in-process Go. A partial "limit" would give a
false sense of safety, so we state the boundary plainly:

> **A user tool can allocate unbounded memory.** Run only tools you trust for
> their resource behavior, or isolate them yourself at the OS level (process
> `rlimit`/cgroup, container). Memory isolation is the caller's responsibility.

(Go arenas do not change this: they are an allocation strategy, not a cap, only
affect memory explicitly routed through them, are unsafe across trust boundaries,
and remain a frozen `GOEXPERIMENT`. python remains the one component with a hard
memory cap, via its wasm linear-memory limit — §9.)

## 12. Threat model and stated limitations

- Prevented: path traversal / symlink escape (`fs`), host PATH leakage
  (ExecHandler), SSRF and credential leakage (netpolicy), infinite loops /
  fork bombs (count + timeout), python memory runaway (wasm cap).
- Weaknesses (stated): **no memory cap for user tools** — out of scope by design
  (§11); run only trusted tools or isolate at the OS level. No hard memory cap for
  pure-Go built-in commands either (bounded by data-flow limits + timeout, not a
  heap ceiling). CPU hard cap relies on timeout.
- The one exception with a real hard memory cap is **python**, via its wasm
  linear-memory limit (§9).

## 13. Testing strategy

The methodology is modeled on just-bash's (studied directly — see §17), adapted
to Go idioms.

- **Coverage gate ≥90% per package.** Every package ships unit tests sufficient to
  reach ≥90% statement coverage; `make cover` enforces the threshold and fails
  otherwise (usable directly in CI).
- **Differential / fixture tests** (just-bash `comparison-tests`): a fixture
  runner records real `/bin/bash` + coreutils output once into JSON golden files
  under `testdata/` (keyed by a hash of command + seed files), then replays them
  so CI needs no real bash. A `-record` flag (env `SHEENA_RECORD=1`) re-records;
  fixtures can be **locked** to pin Linux behavior across macOS/Linux. One
  fixture file per command mirrors `tools/`.
- **Spec compatibility tests** (just-bash `spec-tests`): import upstream / busybox
  test suites for `awk`, `grep`, `sed`, `jq`, and core bash to validate semantics
  beyond our own cases.
- **Access control via Go example tests**: `Example…` functions that both document
  usage and assert the security guarantees — e.g. `ExampleSandbox_deniedNetwork`,
  `ExampleSandbox_pathTraversalBlocked`, `ExampleSandbox_overlayNoHostWrite`.
  Their `// Output:` blocks make the enforced behavior visible and verified.
- **Dedicated security tests, organized by category** (just-bash `security/`):
  - *sandbox escape*: no host `/etc/passwd` `/etc/shadow` `~` `/proc` `/sys`;
    writes stay in the vfs; host PATH and secrets never leak into env.
  - *limits*: DoS / memory-exhaustion / output-size / pipeline / command-count
    overflow / timeout — each asserted rejected or aborted.
  - *path / injection escape*: `../`, symlink escape, absolute paths.
  - *network*: SSRF (127.0.0.1 / 169.254.169.254), redirect crossing, method
    restriction, default-deny.
  - *library-backed command escape*: adversarial inputs to jq/yq/sqlite3/awk that
    attempt information disclosure or resource abuse (the Go analog of
    just-bash's prototype-pollution / RCE probes).
- **Agent-scenario tests** (just-bash `agent-examples`): realistic end-to-end
  workflows driven through the public API (codebase exploration, code review,
  log analysis, multi-file migration, python scripting) — these exercise the full
  stack and double as API-ergonomics validation.
- **README / example validation**: examples in docs are backed by compiled Go
  example tests so they cannot rot (just-bash validates its AGENTS.md examples the
  same way).
- **bash integration tests**: pipe / redirect / glob / subshell semantics.

## 14. Benchmarks — the "lightweight" claim must be measured

Sheena promises a sandbox lighter than a microVM, cheap enough to spin up **many
instances** on the agent's host with **low per-call overhead**. That claim is
verified by Go benchmarks (`*_test.go` `Benchmark…`, run via `make bench`) and
CI regression tracking.

- **Startup / footprint**: `BenchmarkNew` (sandbox construction), and a
  massed-instances benchmark creating N=10k sandboxes to measure per-instance
  time and `B/op`/`allocs/op` (via `testing.B.ReportAllocs` and
  `runtime.MemStats`), proving thousands can coexist.
- **Per-call overhead**: `BenchmarkExecBash` for a trivial command (`true`,
  `echo`) to isolate parse + interp + dispatch overhead from command work; and
  representative pipelines (`cat | grep | wc`).
- **Concurrency / scale**: `BenchmarkExecBashParallel` (`b.RunParallel`) to
  confirm throughput scales and there is no global lock contention when many
  sandboxes run simultaneously — the core use case (agent host running lots of
  tool calls).
- **Comparative context**: document overhead relative to raw `os/exec` of the
  real command, so the sandbox tax is explicit.
- **Regression guard**: capture `benchstat`-comparable output; `make bench` is
  runnable in CI to catch overhead regressions. Keep an eye on allocations, not
  just ns/op, since mass-startup is allocation-sensitive.

## 15. Tooling: `golangci-lint`, `Makefile`, and `tools.mod`

Dev-only tools are kept out of the runtime module graph by recording them in a
separate **`tools.mod`** (not the root `go.mod`), so `go.mod` carries only
runtime dependencies.

- Add a tool: `go get -tool -modfile=tools.mod github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest`
- Run a tool: `go tool -modfile=tools.mod golangci-lint run ./...`
- Lint must pass; `make lint` is the canonical entry point.

`.golangci.yml` enables a sensible linter set (govet, staticcheck, errcheck,
revive, gofumpt, ineffassign, misspell, etc.).

`Makefile` targets:

```make
lint:   ; go tool -modfile=tools.mod golangci-lint run ./...
fmt:    ; go tool -modfile=tools.mod gofumpt -w .
test:   ; go test ./...
cover:  ; ./scripts/cover.sh 90        # per-package ≥90% gate, else non-zero exit
bench:  ; go test -run '^$' -bench . -benchmem ./...
tidy:   ; go mod tidy && go mod tidy -modfile=tools.mod
tools:  ; go get -tool -modfile=tools.mod ...   # sync dev tools
```

## 16. Open decisions

1. **Dependencies**: adopt awk=goawk / jq=gojq / sqlite3=modernc.org/sqlite /
   html-to-markdown=JohannesKaufmann. yq and sed need evaluation (yq → fall back
   to `gojq + goccy/go-yaml` if heavy; sed → subset from scratch or `Go.Sed`).
2. **python opt-in at compile time** via build tag (keep binaries small when
   unused).
3. **module path** `github.com/goccy/sheena` for `go.mod`.

## 17. Prior art studied: just-bash

Sheena's testing methodology and public-API ergonomics are informed by a direct
reading of vercel-labs/just-bash. Concrete borrowings:

- **API shape**: `new Bash({ files, cwd, env, executionLimits, network, fs })` +
  `bash.exec(cmd) -> {stdout, stderr, exitCode}` → our `New(Policy)` +
  `ExecBash`/`CallTool` returning `Result`. `Policy.Files` mirrors `files`.
- **Custom commands**: `defineCommand(name, (args, ctx) => …)` with
  `ctx.{stdin, fs, cwd}` → `tools.Func` + `ExecContext`.
- **Host tools inside the sandbox**: `createExecutor({ tools })` + `invokeTool` +
  `customCommands` → user Go tools in the Registry (§11).
- **Tool integration**: just-bash keeps the AI-SDK glue in a *separate* package
  (`bash-tool`, for the Vercel `ai` SDK) — confirming an adapter should not be
  mandatory. Sheena makes `Tools()`/`CallTool()` usable with any SDK directly.
- **Testing**: fixture-based differential tests, upstream spec suites,
  category-organized security tests, and agent-scenario end-to-end tests — all
  reflected in §13.
- **Not applicable to Go**: just-bash's prototype-pollution / JS-RCE hardening is
  JS-runtime specific; our analog is adversarial testing of library-backed
  commands (jq/yq/sqlite3/awk) and the out-of-process hardening option (§12).
