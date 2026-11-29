# nib

> **Craftsmanship at agent speed.**

An agent for developers who want agentic speed without losing craftsman control. `nib` is the base agent, put together from `kit/` blocks, with coding added by extensions. **The agent is the product**: embeddable, extensible, frontend-agnostic. [cmd/nib/README.md](cmd/nib/README.md) describes what it does and how to run it.

## Module map

Go modules, each with its own `go.mod` (the `Makefile`'s `MODULES` lists them). Dependency direction (no reverse edges):

```
ai → agent → kit → cmd/nib
                └→ coding → cmd/agent
                      │
            engine ───┘   (engine has zero nib deps; coding imports it)
```

| Module | Role |
|--------|------|
| `ai/` | LLM providers, OAuth, `llmconfig` profiles, `brand` (names, `NIB_*` env catalog) |
| `agent/` | Core multi-turn LLM loop, tool dispatch, hooks — knows nothing about coding, memory, UI |
| `kit/` | The blocks: `kit.Tool`, memory, commands, skills, MCP, A2A, permissions, LSP, extensions, and `kit/nib`, which assembles them |
| `cmd/nib` | `nib`, the base agent, on `kit/` + `ai/` only |
| `engine/` | Parked: the editor engine (buffer, syntax highlighting, validators, LSP, lint) |
| `coding/` | Parked: the earlier coding agent (`agent`, `session`, `headless`, `wire`, tools) |
| `cmd/agent` | Parked: `nib-agent`, the earlier headless binary on `coding/` |

`ai`, `agent`, and `kit` are released for other programs to import. [STABILITY.md](STABILITY.md) says which of their packages carry a compatibility promise and how a breaking change is marked. The parked modules are kept building until they are removed.

## Building

```bash
make build      # compile every module and produce the binaries under cmd/*/bin
make install    # symlink nib-agent and nib into ~/.local/bin
make test       # go test -race across every module
bash pre-commit.sh   # gofmt, module tidy, vet, and golangci-lint checks per module
```

## Running

`cmd/nib/bin/nib`; its flags and commands are in [cmd/nib/README.md](cmd/nib/README.md#usage). The parked headless binary:

```bash
cmd/agent/bin/nib-agent "fix the failing test" internal/foo.go
echo "fix lint" | cmd/agent/bin/nib-agent --output json
```

Runtime knobs are `NIB_*` environment variables (e.g. `NIB_MCP`, `NIB_TASK_TOKEN_BUDGET`, `NIB_TOOL_OUTPUT_CAP_DISABLED`); the catalog with doc comments lives in `ai/brand/brand.go`.

## License

Apache-2.0 — see [LICENSE](LICENSE) and [NOTICE](NOTICE).
