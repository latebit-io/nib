# nib

`nib` is the base agent: the default assembly of `kit/` blocks (memory, skills, `AGENTS.md`, MCP, A2A, extensions), put together by `kit/nib`. It is built entirely on `kit/`, `ai/`, and stdlib (MCP and A2A through their official Go SDKs inside `kit/mcp` and `kit/a2a`), and never on `agent/` directly. The depguard rule in `.golangci.yml` enforces that boundary: if nib needs the loop itself, kit is missing something.

## Usage

```sh
nib                     # start a session in the terminal
nib -m "<message>"      # run once on the given prompt; -m - reads it from stdin
nib -m "<message>" --output json   # print the run's result as JSON: success, summary, errors
nib --list              # print the session index
nib --show <id>         # print a specific session's memory page
nib --plugins           # print the manifest (provider, store, context files, extensions, tools, MCP servers, A2A agents) and exit
nib --approve           # start a session that asks before each command and file change
nib plugin list         # installed plugins; also install <source>, remove, enable, disable, trust, untrust <id>
nib serve               # serve this project's nib as an A2A agent on 127.0.0.1:8765 (--addr to change)
nib acp                 # let an editor host nib over the Agent Client Protocol, on stdin and stdout
nib login <profile>     # sign in to a model profile's provider (chatgpt, copilot) and keep the sign-in
nib mcp trust           # allow the MCP servers this project's .mcp.json names
nib mcp login <name>    # sign in to an HTTP MCP server in the browser and keep the sign-in
```

In a session, a line goes to the agent and its answer streams back, with one line per tool call. Ctrl-C stops a run, or leaves when nothing is running. A line typed while the agent works is queued as a follow-up. `/help` lists the commands: `/clear`, `/quit`, `/extension`, `/approve`, `/model`, `/usage` and `/compact` (send older tool output as one line each from the next request, to free context).

Markdown slash commands are prompt templates: a file in `.project/commands`, `<user-config-dir>/nib/commands` or an enabled plugin becomes `/<name>`, its body sent as your message with `$1`, `$2` and `$@` (or `$ARGUMENTS`) replaced by the arguments. Frontmatter may set `name`, `description` and `aliases`. On a clash the project's wins, then yours, then a plugin's, then an MCP prompt, and the others are left out without a word. None replaces one of nib's own commands: the session warns about such a command, and about a file it cannot load or a clashing alias.

nib acts without asking by default; the shell still refuses in-place edits and destructive commands. Those refusals read the command text: they catch the common forms and are not a sandbox. In approve mode (`--approve`, or `/approve on` in a session) it asks before every call that may change something: shell commands, file changes, memory writes, skills and MCP tools. Reads are not asked about. A file change is shown as a diff under the question. Answer `y`, `a` (always, for the rest of the session) or `n`. A risky shell command runs only when you approve that call. The commands a skill runs when it loads (its `` !`command` `` lines) go through the same shell, so they are refused, asked about and hooked like any other; without the `workspace` extension they do not run.

Long sessions are kept in bounds automatically. Tool output is sent whole once, then cut to its head; when the conversation is long, older output is reduced to a line (`NIB_TOOL_OUTPUT_CAP_DISABLED=1` turns both off). A response cut off at the output limit is retried with a higher limit. `--budget <tokens>` (or `NIB_TASK_TOKEN_BUDGET`) ends the session's runs once that many tokens are used.

`AGENTS.md` (or `CLAUDE.md`) files from the repository root down to the working directory are added to the system prompt as reference data, nearest last.

MCP servers come from `NIB_MCP` (`name=command args` or `name=https://endpoint`, separated by `;`) and from the project's `.mcp.json`. In `.mcp.json`, `command` is the program, taken whole, and `args` are its arguments; an HTTP server has `url` (and optionally `"type": "http"`, `headers`, and `oauth.clientId` for a client registered ahead of time). Use https for an HTTP endpoint; plain http is allowed, since a service mesh or a TLS proxy may secure it, and a session warns at start when headers would go over it to another network, whether or not the server then starts. An OAuth sign-in needs https unless the server is on this machine: its token is never sent over plain http to another machine. The deprecated HTTP+SSE transport (`"type": "sse"`) is refused. Header values may use `${NAME}` from the environment, except in a project's file. A project's servers start only after `nib mcp trust`, and again after the file changes.

nib speaks MCP revision 2026-07-28 and falls back to 2024-11-05 through 2025-11-25 for older servers. A server's tools are named `mcp__<server>__<tool>`; its prompts are slash commands of the same form (`/mcp__<server>__<prompt> args`, the last argument taking the rest of the line); its resources are reached through `list_mcp_resources` and `read_mcp_resource`; its instructions join the system prompt. When a server's tools or prompts change, the session picks them up after the current step. A server that asks you something mid-call (elicitation) is answered in the session: a form field by field with a review before it is sent, or a page to open in the browser after a yes; without a session (`-m`) the question is dismissed.

Plugins are Claude Code plugins, installed with `nib plugin install <path|owner/repo|git-url>` into `<user-config-dir>/nib/plugins`. An installed plugin's skills load at once. Its hooks, MCP servers and agents run code, so they start only after `nib plugin trust <id>`; the session names the plugins that are not trusted.

Hooks follow Claude Code's protocol: `PreToolUse` and `PostToolUse` around each tool call (matched by Claude Code's tool names, such as `Bash` or `Write`, or by nib's), `UserPromptSubmit` before a prompt is sent, `Stop` when the agent has answered (in a session, a hook that blocks sends it back to work, at most three times before you type again), `SubagentStop`, `SessionStart` (its output joins the system prompt) and `SessionEnd`. A hook gets Claude Code's JSON on stdin and runs in the project with `CLAUDE_PROJECT_DIR`, `CLAUDE_PLUGIN_ROOT` and `CLAUDE_PLUGIN_DATA` set; exit 2 blocks, `timeout` is in seconds. A hook that asks for approval (`"permissionDecision": "ask"`) refuses the call: a session cannot ask from inside a hook yet.

Subagents are agent definitions (Markdown with `name`, `description`, `tools`, `model`, `maxTurns` frontmatter) in `.project/agents`, `<user-config-dir>/nib/agents`, or a trusted plugin. Each becomes a tool `agent_<name>`; the model gives it a task, and a separate agent does it with the session's tools (narrowed by `tools`, which may scope the shell, like `Bash(git *)`) and the session's approvals, budget and hooks, and returns its answer. A skill marked `context: fork` runs the same way, as `skill_<name>`. A definition with `isolation: worktree` runs in a git worktree of its own, on a new branch, made from the last commit in `<user-cache-dir>/nib/worktrees`: when it changed nothing there the worktree and branch are removed, and otherwise the answer says where they are, for you to review and merge.

An HTTP server that needs OAuth is signed in to once with `nib mcp login <name>`. The sign-in is kept in `<user-config-dir>/nib/mcp-auth.json` (readable only by you) and refreshed by later sessions; a session never opens a browser itself, and a server whose sign-in is missing or expired is reported with the command to run.

Other agents are reached over A2A (Agent2Agent v1.0). List them in `<user-config-dir>/nib/a2a.json` or `NIB_A2A`, in the same JSON: `{"agents": {"<name>": {"url": "https://agent.example/", "headers": {"Authorization": "Bearer ${TOKEN}"}}}}`; the variable wins on a name both define. `url` is where the agent card is (its well-known path is added when the URL has none). Use https; plain http is allowed, and a session warns at start when headers would go over it to another network, whether or not the agent then connects. Header values may use `${NAME}` from the environment and go only to that agent's origin. Each agent becomes a tool `a2a__<name>` that sends a message and returns the answer. The answer names its conversation, and the task when the agent asks for more; passing them back continues it, so the session's agent and its subagents never share one by accident. A call waits at most 30 minutes for an answer, and responses over 8 MiB are refused. A repository cannot add agents: the list is yours alone.

`nib serve` serves the project's nib as an A2A agent over JSON-RPC, with the card at `/.well-known/agent-card.json`. It listens on this machine only. Every request but the card's needs `Authorization: Bearer <token>`; the token is created on first use in `<user-config-dir>/nib/a2a-token` (readable only by you, refused otherwise). Messages run one at a time, without asking (nobody is there to answer). While it runs, the server keeps the history of the 64 most recent conversations, up to 200 messages each; a follow-up to a conversation dropped from them starts without its history.

`nib acp` lets an editor host nib over the Agent Client Protocol (version 1), as JSON-RPC on stdin and stdout: set the editor's agent command to `nib acp`. The editor opens a session for each conversation and names its project; the session is the one `nib` runs in a terminal, with the same blocks, hooks and slash commands (`/quit` aside: the editor ends a session). The answer streams into the editor; each tool call is shown with its kind, the files it touches and its output. A file change shows its diff in the question, in approve mode. The permission modes are the editor's to switch: sessions start autonomous, or in approve mode with `nib acp --approve`, where the editor shows each question with allow, always allow and reject. Stopping a turn in the editor stops the run and keeps the conversation.

When the editor offers its file system, `read_file`, `write_file`, `edit_file` and `apply_patch` read and write through it, so changes not yet saved are seen and a write lands in the open buffer. nib still decides which files may be reached; finding files (`glob`, `list_dir`, `search_project`), the shell, and a subagent in its own worktree use the disk. The MCP servers the editor passes with a session start as your own, beside those of `NIB_MCP`, which keep their names; an HTTP+SSE one is refused with a note. A project with no credentials tells the editor a sign-in is needed, and each profile that signs in is offered as a terminal sign-in (`nib acp login <profile>`, which is `nib login`). What a session started without (a server waiting for `nib mcp trust`, a file that did not load) is shown before the first answer, since an editor does not show stderr. Sessions of one project share its memory store; a project that a `nib` in a terminal already has open cannot be opened by the editor until that one ends. Not offered: reloading an earlier session, images and audio, the editor's terminals, and token usage.

Extensions add tools. `workspace` (a shell, plus file and search tools confined to the project) is on by default. Its glob and search skip what `.gitignore` leaves out; an edit whose text was copied with `read_file`'s line numbers, or with other indentation, still applies when it can only mean one place. Switch them in `<user-config-dir>/nib/extensions.json` (`{"enable": [], "disable": []}`), per run with `--with` and `--without`, or in a session with `/extension on|off <name>`. The later level decides.

`code` (off by default) asks the project's language servers through one tool, `lsp`: a symbol's definition, references and hover text (named by its line and its text on that line), a file's outline, symbols by name, and a file's problems. After each `edit_file`, `write_file` or `apply_patch`, the result lists the errors and warnings the file's server then reports, or for Go without a server, its syntax errors. Servers found on PATH are used (gopls, rust-analyzer, typescript-language-server, clangd, lua-language-server); `<user-config-dir>/nib/lsp.json` adds or replaces them: `{"servers": {"<language>": {"command": "...", "args": [], "extensions": [".ext"]}}}`. A server starts when a file of its language is first asked about.

`patch` (off by default) adds `apply_patch`, the patch format OpenAI's models are trained on: added, deleted, updated and moved files in one call, every file checked before any is written. In approve mode, the question shows each file's diff.

Optional flags:

- `--root <path>` — working directory for bash and demarkus root (default: cwd)
- `--debug` — write debug log to `<user-cache-dir>/<brand>/nib-debug.log`

## Memory layout

Sessions persist to demarkus under:

- `/nibster/index.md` — running index of all sessions, one line per run
- `/nibster/sessions/<session-id>.md` — per-session memory page authored by the agent

Session ID format: `YYYY-MM-DD-HHMMSS-<slug>-<8hex>` (UTC; slug derived from the message, lowercase alphanumeric, ~30 chars max; 8 hex chars of random entropy so same-second runs never collide).

The binary owns the index write (reliability — agents can run out of budget); the agent owns the session content (autonomy — that's the work product).

## Provider config

Resolved via `ai/llmconfig`:

1. Hardcoded defaults
2. `<UserConfigDir>/<brand>/llm.json` (global)
3. `<root>/.project/llm.json` (project-local)
4. Env vars (`LLM_API_KEY`, `LLM_BASE_URL`, `LLM_MODEL`, or profile-specific keys)

A profile with `oauth_provider` (the built-in `chatgpt` and `copilot`) signs in instead of taking a key: `nib login <profile>` runs the provider's sign-in (ChatGPT in the browser, Copilot with a code to enter on GitHub) and keeps the token in `<user-config-dir>/nib/auth.json` for later sessions, which refresh it. A key saved by an earlier nib-code in `keys.json` is used when the environment has none.

A profile's `api` names the wire format: `chat` (OpenAI-compatible chat completions), `messages` (Anthropic) or `responses` (Open Responses, `<base_url>/responses`). Without it, an `anthropic.com` base URL speaks `messages` and anything else `chat`.

## Exit codes

- `0` — success
- `1` — agent runtime error
- `2` — setup / configuration error (missing credentials, bad flags, etc.)
