# nib

> **Craftsmanship at agent speed.**

nib is an agent for developers who want agentic speed without giving up control. It is one binary, built on open standards, with coding added by extensions. It is also a Go library: the same blocks the binary is assembled from are released for other programs to build on.

## What you get

**One binary, four ways to drive it.** The agent is the same in each; only the frontend differs.

| Frontend | Command | For |
|---|---|---|
| Terminal session | `nib` | A conversation, with slash commands and an approve mode |
| Single run | `nib -m "<message>"` | Scripts and CI; `--output json` prints the result as JSON |
| Agent2Agent server | `nib serve` | Other agents calling this project's nib |
| Editor | `nib acp` | An editor hosting nib over the Agent Client Protocol |

**Coding by extension.** nib acts on a project through extensions, which you switch per run or per session:

- `workspace` (on by default): a shell, plus file and search tools confined to the project.
- `code`: the project's language servers through one tool, and diagnostics after each edit.
- `patch`: multi-file patches in one call.

**One memory across agents.** nib remembers through your demarkus soul, the same versioned store the demarkus plugins for Claude Code, Cursor, OpenCode and pi use: what one agent records, the others recall. It comes built in.

**Plugins, hooks and subagents.** Claude Code plugins install as they are; their hooks and agent definitions follow Claude Code's formats.

[cmd/nib/README.md](cmd/nib/README.md) describes all of it in detail.

## Standards

nib implements open standards where one exists, so its skills, tools and agents are not tied to it.

| Standard | nib's part | Version | Checked by |
|---|---|---|---|
| [Agent Skills](https://agentskills.io) | Loads `SKILL.md` skills from the project, your own directories and plugins | | nib's tests |
| [AGENTS.md](https://agents.md) | Reads the files from the repository root down to the working directory | | nib's tests |
| [Model Context Protocol](https://modelcontextprotocol.io) | Client over stdio and HTTP, with OAuth: tools, prompts, resources, elicitation | 2026-07-28, falling back to 2024-11-05 | nib's tests |
| [Open Responses](https://www.openresponses.org) | Model provider | release 2026-04-24 | [`conformance/`](conformance/), in CI |
| [Agent2Agent](https://a2a-protocol.org) | Client and server | 1.0 | nib's tests |
| [Agent Client Protocol](https://agentclientprotocol.com) | Agent side, for editors | 1 | nib's tests |

What "checked" means here, plainly: only the Open Responses provider is checked against the standard's own document. Every request it sends and every stream event it reads is validated against that release's OpenAPI schema. For the other standards no outside conformance suite runs in this repository. MCP and A2A go through their official Go SDKs; for Agent Skills and AGENTS.md we know of no suite that tests a consumer.

## Quick start

Needs git and Go 1.27.

```bash
curl -fsSL https://raw.githubusercontent.com/latebit-io/nib/main/install.sh | sh
export LLM_API_KEY=...        # OpenRouter by default
nib                           # a session in the current project
nib --toad                    # the same session inside Toad
```

The installer builds `main` and puts `nib` in `~/.local/bin`. With [uv](https://docs.astral.sh/uv) present it also installs [Toad](https://github.com/batrachianai/toad), the terminal front end `nib --toad` opens. It reads these variables:

| Variable | Does |
|---|---|
| `NIB_REF` | The branch or tag to build. Default `main`. A tag from before `nib --toad` builds a nib without it. |
| `NIB_BIN_DIR` | Where nib goes. Default `~/.local/bin`. |
| `NIB_NO_TOAD` | Set, to any value, to skip installing Toad. |
| `NIB_SRC` | A checkout to build in place of a fresh clone. |
| `NIB_REPO` | The repository to clone. Default `https://github.com/latebit-io/nib`. |

From a checkout, `make build && make install` links nib into `~/.local/bin` instead of copying it.

Another provider is a profile away: OpenAI-compatible chat, Anthropic Messages, Open Responses, or a ChatGPT or Copilot sign-in (`nib login <profile>`). See [provider config](cmd/nib/README.md#provider-config).

A script pipes the message in and reads the result as JSON:

```bash
echo "fix lint" | nib -m - --output json
```

## Building on nib

The agent is a library first. This is all it takes to run one on an Open Responses endpoint and print its answer as it streams:

```go
provider := llm.NewResponsesAPI("https://api.example.com/v1", "a-model",
	llm.StaticKeyAuth(os.Getenv("LLM_API_KEY")), "")
a, err := kit.New(kit.Config{Provider: provider})
if err != nil {
	return err
}
defer a.Close()

sub, err := a.Subscribe(kit.SubscribeOptions{})
if err != nil {
	return err
}
printed := make(chan struct{})
go func() {
	defer close(printed)
	for ev := range sub.Events() {
		if token, ok := ev.(event.AgentToken); ok {
			fmt.Print(token.Text)
		}
	}
}()

_, err = a.Run(context.Background(), []llm.Message{{Role: "user", Content: "say hello"}})
a.Close() // ends the subscription, so the reader finishes
<-printed
return err
```

Tools, slash commands and hooks go in a `kit.Toolset`. [`kit/example_test.go`](kit/example_test.go) is a compiled example of the same shape.

### Modules

Go modules, each with its own `go.mod` (the `Makefile`'s `MODULES` lists them). Dependencies point one way:

```
ai → agent → kit → cmd/nib
 └→ conformance
```

| Module | Role |
|--------|------|
| `ai/` | Model providers, OAuth, `llmconfig` profiles, `brand` (the product's names) |
| `agent/` | The multi-turn loop, tool dispatch and hooks. It knows nothing of coding, memory or frontends. `kit` is the curated way in; import `agent` for the bare loop and its events |
| `kit/` | The blocks: `kit.Tool`, commands, skills, plugins, MCP, A2A, permissions, LSP, extensions, and `kit/nib`, which assembles them |
| `cmd/nib` | `nib`, the binary, on `kit/` and `ai/` only, with the memory plugin it bundles |
| `conformance/` | Checks against the standards' own documents, and `parity/`, which runs a built nib against a scripted model. Not released |

[`blood/`](blood/README.md) is an early nib binary in [Blood](https://blood-lang.org), checked by the same `parity/` tests. It is not a Go module and nothing here depends on it.

### Stability

`ai`, `agent` and `kit` are released together and are on v0. [STABILITY.md](STABILITY.md) says which packages carry a compatibility promise (all of `ai` and `agent`, five packages of `kit`), how a breaking change is marked, and when v1 will be considered. CI fails a break that is not marked.

## Developing

```bash
make build           # compile every module and produce cmd/nib/bin/nib
make test            # go test -race across every module
bash pre-commit.sh   # gofmt, module tidy, vet and golangci-lint per module
make api-check       # compare the stable surface with the last release
bash blood/pre-commit.sh  # needs Blood: check, lint, test and build blood/
make blood-parity    # needs Blood: the same, then the parity tests on it
```

`conformance/parity` builds `cmd/nib` and runs it. Set `NIB_BIN` to an absolute path to run another binary instead.

Runtime knobs are `NIB_*` environment variables (such as `NIB_MCP`, `NIB_TASK_TOKEN_BUDGET`, `NIB_TOOL_OUTPUT_CAP_DISABLED`). Each is documented beside the code that reads it: the binary's own in `cmd/nib/env.go`, the rest in their packages (`NIB_A2A` in `kit/a2a`).

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
