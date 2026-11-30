# nib

> **Craftsmanship at agent speed.**

An agent for developers who want agentic speed without losing craftsman control. `nib` is the base agent, put together from `kit/` blocks, with coding added by extensions. **The agent is the product**: embeddable, extensible, frontend-agnostic. [cmd/nib/README.md](cmd/nib/README.md) describes what it does and how to run it.

## Module map

Go modules, each with its own `go.mod` (the `Makefile`'s `MODULES` lists them). Dependency direction (no reverse edges):

```
ai → agent → kit → cmd/nib
 └→ conformance
```

| Module | Role |
|--------|------|
| `ai/` | LLM providers, OAuth, `llmconfig` profiles, `brand` (names, `NIB_*` env catalog) |
| `agent/` | Core multi-turn LLM loop, tool dispatch, hooks — knows nothing about coding, memory, UI. `kit` is the curated way in; import `agent` directly for the bare loop and its events |
| `kit/` | The blocks: `kit.Tool`, memory, commands, skills, MCP, A2A, permissions, LSP, extensions, and `kit/nib`, which assembles them |
| `cmd/nib` | `nib`, the base agent, on `kit/` + `ai/` only |
| `conformance/` | Checks against the specifications' own documents. Today: the Open Responses provider against that standard's OpenAPI document (release 2026-04-24), requests and streams both. Not released |

`ai`, `agent`, and `kit` are released for other programs to import. [STABILITY.md](STABILITY.md) says which of their packages carry a compatibility promise and how a breaking change is marked.

## Building

```bash
make build      # compile every module and produce cmd/nib/bin/nib
make install    # symlink nib into ~/.local/bin
make test       # go test -race across every module
bash pre-commit.sh   # gofmt, module tidy, vet, and golangci-lint checks per module
```

## Running

`cmd/nib/bin/nib`; its flags and commands are in [cmd/nib/README.md](cmd/nib/README.md#usage). A script pipes the message in and reads the result as JSON: `echo "fix lint" | cmd/nib/bin/nib -m - --output json`.

Runtime knobs are `NIB_*` environment variables (e.g. `NIB_MCP`, `NIB_TASK_TOKEN_BUDGET`, `NIB_TOOL_OUTPUT_CAP_DISABLED`); each is documented beside the code that reads it: the binary's own in `cmd/nib/env.go`, the rest in their packages (`NIB_A2A` in `kit/a2a`).

## License

Apache-2.0 — see [LICENSE](LICENSE) and [NOTICE](NOTICE).
