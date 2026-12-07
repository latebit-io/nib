# nib

`nib` is the base agent: the default assembly of `kit/` blocks (skills, `AGENTS.md`, MCP, A2A, plugins, extensions), put together by `kit/nib`. It is built entirely on `kit/`, `ai/`, and stdlib (MCP and A2A through their official Go SDKs inside `kit/mcp` and `kit/a2a`), and never on `agent/` directly. The depguard rule in `.golangci.yml` enforces that boundary: if nib needs the loop itself, kit is missing something.

## Usage

```sh
nib                     # start a session in the terminal
nib -m "<message>"      # run once on the given prompt; -m - reads it from stdin
nib -m "<message>" --output json   # print the run's result as JSON: success, summary, errors
nib --plugins           # print the manifest (provider, context files, plugins, extensions, tools, MCP servers, A2A agents) and exit
nib --approve           # start a session that asks before each command and file change
nib plugin list         # installed plugins; also install <source>, update, remove, enable, disable, trust, untrust <id>
nib plugin marketplace add <source>   # add a catalog of plugins; then nib plugin install <plugin>@<marketplace>
nib serve               # serve this project's nib as an A2A agent on 127.0.0.1:8765 (--addr to change)
nib acp                 # let an editor host nib over the Agent Client Protocol, on stdin and stdout
nib login <profile>     # sign in to a model profile, or save its API key; nib login alone lists the profiles
nib mcp add <name> <command-or-url>   # keep an MCP server; nib mcp list shows them, nib mcp remove <name> drops one
nib mcp trust           # allow the MCP servers this project's .mcp.json names
nib mcp login <name>    # sign in to an HTTP MCP server in the browser and keep the sign-in
```

In a session, a line goes to the agent and its answer streams back, with one line per tool call. Ctrl-C stops a run, or leaves when nothing is running. A line typed while the agent works is queued as a follow-up. `/help` lists the commands: `/clear`, `/quit`, `/extension`, `/approve`, `/model`, `/login`, `/usage` and `/compact` (send older tool output as one line each from the next request, to free context).

Markdown slash commands are prompt templates: a file in `.project/commands`, `~/.nib/commands` or an enabled plugin becomes `/<name>`, its body sent as your message with `$1`, `$2` and `$@` (or `$ARGUMENTS`) replaced by the arguments. Frontmatter may set `name`, `description` and `aliases`. On a clash the project's wins, then yours, then a plugin's, then an MCP prompt, and the others are left out without a word. None replaces one of nib's own commands: the session warns about such a command, and about a file it cannot load or a clashing alias.

nib acts without asking by default; the shell still refuses in-place edits and destructive commands. Those refusals read the command text: they catch the common forms and are not a sandbox. In approve mode (`--approve`, or `/approve on` in a session) it asks before every call that may change something: shell commands, file changes, skills and MCP tools. An MCP tool its server declares read-only is not asked about, when the server is one of your own or a trusted plugin's; a server from the project's `.mcp.json` is always asked about. Reads are not asked about. A file change is shown as a diff under the question. Answer `y`, `a` (always, for the rest of the session) or `n`. A risky shell command runs only when you approve that call. The commands a skill runs when it loads (its `` !`command` `` lines) go through the same shell, so they are refused, asked about and hooked like any other; without the `workspace` extension they do not run.

Long sessions are kept in bounds automatically. Tool output is sent whole once, then cut to its head; when the conversation is long, older output is reduced to a line (`NIB_TOOL_OUTPUT_CAP_DISABLED=1` turns both off). A response cut off at the output limit is retried with a higher limit. `--budget <tokens>` (or `NIB_TASK_TOKEN_BUDGET`) ends the session's runs once that many tokens are used.

`AGENTS.md` (or `CLAUDE.md`) files from the repository root down to the working directory are added to the system prompt as reference data, nearest last.

Skills are [Agent Skills](https://agentskills.io): a directory with a `SKILL.md`, in `.project/skills` or `.agents/skills` of the project, in `~/.nib/skills` or `~/.agents/skills`, or in an installed plugin. Each is offered to the model as a tool, and its instructions load when the model calls it. On a name clash the project's wins, then yours, then a plugin's; within one of those, nib's own directory wins over `.agents/skills`. A project skill that is a link to somewhere outside the project is refused. Frontmatter may narrow the tools a skill uses with `allowed-tools` and `disallowed-tools`.

MCP servers come from your own lists, from `NIB_MCP` (`name=command args` or `name=https://endpoint`, separated by `;`) and from the project's `.mcp.json`.

`nib mcp add` keeps a server and takes the arguments of `claude mcp add`, so what a plugin tells the model to run works as written: `nib mcp add [--scope local|user|project] [--transport stdio|http] [--env KEY=value] [--header "Name: value"] <name> <command-or-url> [-- <args>...]`. The scope says where it is kept: `local` (the default) is for this project only and `user` for every project, both in `~/.nib/mcp.json`, which is made readable only by you whenever it is written; `project` is the project's `.mcp.json`, which has to be allowed again with `nib mcp trust` after it changes. A server's own options go after `--`. The transport is taken from the target when left out; HTTP+SSE is not supported. `nib mcp remove <name>` takes a server out of the one list that has it (`--scope` says which when two do), and `nib mcp list` shows every server a session here would start, trusted plugins' included, the list each is kept in, and the ones refused with the reason, without starting any. A server added or removed takes effect in the next session.

In `.mcp.json`, `command` is the program, taken whole, and `args` are its arguments; an HTTP server has `url` (and optionally `"type": "http"`, `headers`, and `oauth.clientId` for a client registered ahead of time). Use https for an HTTP endpoint; plain http is allowed, since a service mesh or a TLS proxy may secure it, and a session warns at start when headers would go over it to another network, whether or not the server then starts. An OAuth sign-in needs https unless the server is on this machine: its token is never sent over plain http to another machine. The deprecated HTTP+SSE transport (`"type": "sse"`) is refused. Header values may use `${NAME}` from the environment, except in a project's file. A project's servers start only after `nib mcp trust`, and again after the file changes.

nib speaks MCP revision 2026-07-28 and falls back to 2024-11-05 through 2025-11-25 for older servers. A server's tools are named `mcp__<server>__<tool>`; its prompts are slash commands of the same form (`/mcp__<server>__<prompt> args`, the last argument taking the rest of the line); its resources are reached through `list_mcp_resources` and `read_mcp_resource`; its instructions join the system prompt. When a server's tools or prompts change, the session picks them up after the current step. A server that asks you something mid-call (elicitation) is answered in the session: a form field by field with a review before it is sent, or a page to open in the browser after a yes; without a session (`-m`) the question is dismissed.

Plugins are how nib is extended on demand, in Claude Code's plugin format. `nib plugin install <path|owner/repo|git-url>` copies one into `~/.nib/plugins`. A plugin written for Claude Code is renamed to nib in that copy, and the install says how many mentions changed. Its manifest directory becomes `.nib-plugin`. The three variables nib sets for a plugin, `CLAUDE_PLUGIN_ROOT`, `CLAUDE_PLUGIN_DATA` and `CLAUDE_PROJECT_DIR`, become `NIB_` ones. "Claude" and "Claude Code" become "nib" in its text: Markdown and text files, and in other files only in comments and in a JSON `description`. In a fenced code block of a Markdown file only a `claude` that starts a shell command is renamed, and nothing in a block of another language. The rest of a script or a config is left to run as it was written, so a class called `Claude`, a string a test compares, the `claude` command and any other `CLAUDE_` variable stay. So does what names something else: a web address, a path, a model or another product. A plugin that already has `.nib-plugin` was written for nib and is installed as it is. nib sets the variables under both names, so a program a plugin runs still finds Claude Code's.

`nib plugin list` also shows the plugins Claude Code has installed on this machine that nib has not, and `nib plugin install <name>` installs one of those from Claude Code's copy, which is left untouched. `nib plugin update <id>` then follows the version Claude Code has. Otherwise `nib plugin update <id>` fetches it again, and `nib plugin marketplace add <source>` adds a catalog in Claude Code's marketplace format, from which `nib plugin install <plugin>@<marketplace>` installs. A plugin brings commands, skills, subagents, hooks, MCP servers (programs or HTTP endpoints), output styles and language servers, from their usual places or from where its manifest says, combined as Claude Code combines them. A command or subagent in a subdirectory carries the directory in its name: `commands/db/migrate.md` is `/<plugin>-db-migrate`. A plugin's language servers join the `code` extension's, after your own list, once the plugin is trusted. An installed plugin's skills load at once. Its MCP servers are named `plugin_<plugin>_<server>`, as Claude Code names them. Its hooks, MCP servers and agents run code, so they start only after `nib plugin trust <id>`; the session names the plugins that are not trusted.

Hooks follow Claude Code's protocol: a plugin declares them in `hooks/hooks.json` or in its manifest. `PreToolUse` and `PostToolUse` around each tool call (matched by Claude Code's tool names, such as `Bash` or `Write`, or by nib's), `UserPromptSubmit` before a prompt is sent, `Stop` when the agent has answered (in a session, a hook that blocks sends it back to work, at most three times before you type again), `SubagentStop`, `SessionStart` (its output joins the system prompt), `SessionEnd`, and `Notification` when the agent waits on you (`permission_prompt` for a call to approve, `elicitation_dialog` for an MCP server's question, its `message` naming the server, not repeating its words; at once, not after a pause as in Claude Code, and no `idle_prompt`: `Stop` marks the end of a turn). A hook gets Claude Code's JSON on stdin and runs in the project with `CLAUDE_PROJECT_DIR`, `CLAUDE_PLUGIN_ROOT` and `CLAUDE_PLUGIN_DATA` set; the shell tool sets `CLAUDE_PROJECT_DIR` too, for the shell lines in a plugin's commands and skills; exit 2 blocks, `timeout` is in seconds. A hook that asks for approval (`"permissionDecision": "ask"`) puts its question to you in a session, and refuses the call where nobody can answer. A hook may give a call other arguments to run with (`updatedInput`), which is what you are then asked about, and a note for you (`systemMessage`), printed on stderr. `apply_patch` answers to `MultiEdit` in a hook's matcher: its hooks run once for each file the patch changes, with that file as `file_path` and its changes as `edits`. After a call, a hook may give the model other output to read (`updatedToolOutput`); a shell result reaches the hook as Claude Code shapes it, with its `stdout`, and other tools' results as text. A hook that defers a call stops it: nib cannot resume one. Each hook is given `transcript_path`: a log of the session's tool calls so far, in Claude Code's shape.

Subagents are agent definitions (Markdown with `name`, `description`, `tools`, `model`, `maxTurns` frontmatter) in `.project/agents`, `~/.nib/agents`, or a trusted plugin. Each becomes a tool `agent_<name>`; the model gives it a task, and a separate agent does it with the session's tools (narrowed by `tools`, which may scope the shell, like `Bash(git *)`) and the session's approvals, budget and hooks, and returns its answer. A skill marked `context: fork` runs the same way, as `skill_<name>`. A definition with `isolation: worktree` runs in a git worktree of its own, on a new branch, made from the last commit in `<user-cache-dir>/nib/worktrees`: when it changed nothing there the worktree and branch are removed, and otherwise the answer says where they are, for you to review and merge.

An HTTP server that needs OAuth is signed in to once with `nib mcp login <name>`. The sign-in is kept in `~/.nib/mcp-auth.json` (readable only by you) and refreshed by later sessions; a session never opens a browser itself, and a server whose sign-in is missing or expired is reported with the command to run.

Other agents are reached over A2A (Agent2Agent v1.0). List them in `~/.nib/a2a.json` or `NIB_A2A`, in the same JSON: `{"agents": {"<name>": {"url": "https://agent.example/", "headers": {"Authorization": "Bearer ${TOKEN}"}}}}`; the variable wins on a name both define. `url` is where the agent card is (its well-known path is added when the URL has none). Use https; plain http is allowed, and a session warns at start when headers would go over it to another network, whether or not the agent then connects. Header values may use `${NAME}` from the environment and go only to that agent's origin. Each agent becomes a tool `a2a__<name>` that sends a message and returns the answer. The answer names its conversation, and the task when the agent asks for more; passing them back continues it, so the session's agent and its subagents never share one by accident. A call waits at most 30 minutes for an answer, and responses over 8 MiB are refused. A repository cannot add agents: the list is yours alone.

`nib serve` serves the project's nib as an A2A agent over JSON-RPC, with the card at `/.well-known/agent-card.json`. It listens on this machine only. Every request but the card's needs `Authorization: Bearer <token>`; the token is created on first use in `~/.nib/a2a-token` (readable only by you, refused otherwise). Messages run one at a time, without asking (nobody is there to answer). While it runs, the server keeps the history of the 64 most recent conversations, up to 200 messages each; a follow-up to a conversation dropped from them starts without its history.

`nib acp` lets an editor host nib over the Agent Client Protocol (version 1), as JSON-RPC on stdin and stdout: set the editor's agent command to `nib acp`. The editor opens a session for each conversation and names its project; the session is the one `nib` runs in a terminal, with the same blocks, hooks and slash commands (`/quit` aside: the editor ends a session). The answer streams into the editor; each tool call is shown with its kind, the files it touches and its output. A file change shows its diff in the question, in approve mode. The permission modes are the editor's to switch: sessions start autonomous, or in approve mode with `nib acp --approve`, where the editor shows each question with allow, always allow and reject. Stopping a turn in the editor stops the run and keeps the conversation.

`nib --toad` opens the session in [Toad](https://github.com/batrachianai/toad), a terminal front end, with this nib as its agent. It takes the session's flags and passes them on: `nib --toad --approve --with patch --root ~/project`. In Toad the `code` extension is on unless a setting or `--without code` switches it off. `--toad` cannot go with `-m` or `--plugins`. Toad is installed with `uv tool install batrachian-toad`.

Images reach the model three ways: an image the editor attaches to a prompt, an image an MCP tool returns, and a file `read_file` is asked for that holds one, whatever its name. Its type is read from its bytes, not from its label: it must be a PNG, JPEG, GIF or WebP of at most 3.75 MB and 8000 pixels on its longer side, and at most 20 images, 20 MB together, go with one message. A slash command takes text only: images sent with one are not used, and the session says so. An image a tool returns that cannot be shown is named in its result, with the reason. An image from a tool goes with the tool's result where the provider takes that (Anthropic), and otherwise in a message just after the results, saying which call each came from. The model must be one that can see: one that cannot answers with its provider's error. When a provider refuses a request that brought new images, the images are taken out of the conversation and not sent again; a lost connection, a rate limit or a spent quota keeps them. Older tool results lose their images when the conversation grows long, as their text is shortened; an image attached to a prompt stays for the whole session.

When the editor offers its file system, `read_file`, `write_file`, `edit_file` and `apply_patch` read and write through it, so changes not yet saved are seen and a write lands in the open buffer. nib still decides which files may be reached; finding files (`glob`, `list_dir`, `search_project`), the shell, and a subagent in its own worktree use the disk. The MCP servers the editor passes with a session start as your own, beside those of `NIB_MCP`, which keep their names; an HTTP+SSE one is refused with a note. A session without credentials opens signed out and says what to do. An editor that runs terminal sign-ins itself is told a sign-in is needed instead, when a sign-in would help: no profile is chosen, or the chosen one signs in. Each profile that signs in is offered to it as a terminal sign-in (`nib acp login <profile>`, which is `nib login`). A chosen profile that takes a key opens signed out in every editor. What a session started without (a server waiting for `nib mcp trust`, a file that did not load) is shown before the first answer, since an editor does not show stderr. The model's to-do list is sent as the agent's plan, and emptied by `/clear`. Not offered: reloading an earlier session, audio, the editor's terminals, and token usage.

Extensions add tools. `workspace` (a shell, plus file and search tools confined to the project) is on by default. Its glob and search skip what `.gitignore` leaves out; an edit whose text was copied with `read_file`'s line numbers, or with other indentation, still applies when it can only mean one place. Switch them in `~/.nib/extensions.json` (`{"enable": [], "disable": []}`), per run with `--with` and `--without`, or in a session with `/extension on|off <name>`. The later level decides. `/extension` lists the installed plugins too and switches them the same way: what a plugin brings is there, or gone, from the next message, and stays so in later sessions. Its MCP servers restart when a switch changes them.

An output style is instructions for how nib answers, which a plugin offers in `output-styles/`. `/output-style` lists them, `/output-style <name>` answers in one from the next message, and `/output-style off` goes back. A trusted plugin may ask for its style whenever it is on; that one then stays in use.

`code` (off by default) asks the project's language servers through one tool, `lsp`: a symbol's definition, references and hover text (named by its line and its text on that line), a file's outline, symbols by name, and a file's problems. After each `edit_file`, `write_file` or `apply_patch`, the result lists the errors and warnings the file's server then reports, or for Go without a server, its syntax errors. Servers found on PATH are used (gopls, rust-analyzer, typescript-language-server, clangd, lua-language-server); `~/.nib/lsp.json` adds or replaces them: `{"servers": {"<language>": {"command": "...", "args": [], "extensions": [".ext"]}}}`. A server starts when a file of its language is first asked about.

`patch` (off by default) adds `apply_patch`, the patch format OpenAI's models are trained on: added, deleted, updated and moved files in one call, every file checked before any is written. In approve mode, the question shows each file's diff.

`todo` (on by default) gives the model a to-do list, `todo_write`, for a task of three or more steps: it sends the whole list each time, each step pending, in progress or done. An editor shows the list as the agent's plan (ACP's `plan` update) instead of as a tool call, and the terminal prints it; a list the tool refuses, or a call a hook blocks, is shown as the failed call it is. A plugin's hook matches it as Claude Code's `TodoWrite`, and a `PostToolUse` hook reads the list as `tool_response.newTodos`; the list before is not given, and steps have no `activeForm`. The list lives in the conversation; nothing is written to disk, and no step order is enforced.

`herdr` (on by default) shows in [Herdr](https://herdr.dev) whether nib is working, blocked on a question to you, idle, or done with a turn, and clears it when the session ends. In a terminal of Herdr Core, which the Herdr desktop app shows (`HC_TERMINAL_ID` set), nib writes the escape sequence Herdr reads from its programs (OSC 7501), as Claude Code does, so it is listed among the app's agents. In a pane of the older Herdr multiplexer (`HERDR_ENV`, `HERDR_PANE_ID` and `HERDR_BIN_PATH` set) it runs that Herdr's command line in the background; a failed report is dropped. A multiplexer run inside the app's terminal sets both, and nib reports to its pane, as the app cannot see past it. Outside both it does nothing. It reports from when the session has an agent, so `nib --plugins` leaves Herdr alone, as does a nib started from nib's own shell (`NIB_HERDR_OWNER` names the nib that reports). `nib acp` reports to the terminal of the editor that starts it, so `toad` in Herdr reports too; with several of its sessions open, Herdr shows the one that needs you soonest, and clears when the last ends. Another tool can follow the same states through a plugin's `Notification` hook.

Optional flags:

- `--root <path>` — the project directory (default: cwd)
- `--debug` — write debug log to `<user-cache-dir>/nib/nib-debug.log`

## Memory

nib's memory is your demarkus soul: the same versioned store the demarkus plugins for Claude Code, Cursor, OpenCode and pi use, kept under `~/.demarkus`. What one agent records, the others recall. Each project has its own root in it, `/<slug>/`, with its index, journal, decisions and plans.

nib does this by running the `demarkus-memory` plugin for Claude Code, renamed on install like any other. A copy is built into the binary: the first start installs and trusts it, and a later nib updates its own copy. The first start also sets the memory up, which downloads the demarkus programs into `~/.demarkus/bin` when another agent has not already; that start takes longer and says so.

What the plugin brings, as in the other agents:

- **Tools:** `mark_fetch`, `mark_lookup`, `mark_publish`, `mark_append` and the rest, named `mcp__plugin_demarkus-memory_demarkus-memory__<tool>` as Claude Code names them.
- **Guidance** at the start of every session: the project's slug and root, and when to recall and what to record.
- **Checks on writes** (tags, the right soul for the project, secrets, near-duplicates) and a reminder to check memory when a question reads like recall.
- **Commands:** `/soul`, `/soul-context`, `/soul-journal`, `/soul-status`, `/soul-init` and the others. Each also has its full name, `/demarkus-memory-<command>`; the short one answers while no command of yours has that name.

To switch it: `nib plugin disable demarkus-memory` turns memory off and `enable` turns it on again. Removing nib's copy only brings it back at the next start, unless `NIB_MEMORY=off` is set, which keeps nib from installing or updating it. A `demarkus-memory` you installed yourself is left alone, whatever its version.

For the plugin's hooks, nib keeps a log of the session's tool calls in the shape of Claude Code's transcript, in `<user-cache-dir>/nib/transcripts`, readable only by you and removed when the session ends (one left by a session that was killed goes after a week). It holds which tool ran on what (a path, a shell command, an address) and whether it failed; no other argument and no result. A shell command is kept as typed, so text written inside one, as in a here-document, is in the log. The plugin reads it to remind the agent to journal after file changes, and to mark a write made after untrusted reading (a web page, a download). `nib serve` keeps no such log, since its callers' runs are unrelated. A check set to ask is put to you in a session; a single run and `nib serve`, with nobody to ask, refuse the write. In approve mode, reading memory is not asked about and writing it is, on the memory server's own word for each tool.

Joining a remote soul with `/soul-join` registers the soul's server with `nib mcp add`; it starts with the next session.

Earlier versions of nib kept a private store per project in `.project/memory`, with their own server and programs in `.project/bin`. nib no longer reads either and deletes nothing: the documents are markdown files there, to copy into the soul by hand if you want them.

## Where nib keeps things

nib's own directory is `~/.nib`: `llm.json`, sign-ins, keys, plugins, and your commands, skills and agents. `NIB_CONFIG_DIR` puts it somewhere else. Logs and transcripts are in the system's cache directory.

Releases up to v0.22 kept this directory in the system's config directory (`~/Library/Application Support/nib` on macOS, `~/.config/nib` on Linux), and nib does not move it. Either leave it and set `NIB_CONFIG_DIR` to it, or move what is in it to `~/.nib` yourself, all but its `plugins` folder: the copies in there hold paths to the old place. Then install your plugins again. Nothing is deleted that way, and what a plugin saved stays in the old folder.

## Choosing a model and signing in

A model profile names a provider, its model and how it authenticates. nib has `anthropic`, `chatgpt`, `copilot`, `fugu`, `gemini`, `minimax` and `openrouter` built in; `llm.json` adds more.

In a session, in the terminal or an editor:

- `/model` lists the profiles, each with its model and whether it is ready, needs a sign-in or needs a key. The profile in use is starred with the model it runs; when a new session would start signed out on it (its key went away, say) or not start at all (a setting it cannot run with), its row says so.
- `/model <profile>` switches provider, `/model <profile> <model>` picks its model too, and `/model <model>` changes the current profile's model. The conversation continues, and the choice is saved in `~/.nib/llm.json` for later sessions.
  - A word that is a profile's name always means the profile. Naming the profile already in use changes nothing and says so; its model is set with both words, as in `/model fugu fugu`.
  - A profile name with spaces goes in double quotes: `/model "team proxy" m1`. Answers show it that way too. Inside the quotes a backslash starts an escape, as in a Go string: `\"` for a quote, `\\` for a backslash. An empty name is refused.
  - A lone word that looks like a mistyped profile is refused, not taken for a model: a profile's name in another letter case, or a word of five letters or more, as long as a profile's name give or take a letter, and one or two edits away from it. The answer names the nearest profile, and, when the session can run it, the two-word command that sets a model of that name.
  - A session running from the `LLM_` variables alone is named `env`: `/model env <model>` changes its model and keeps its endpoint and key, even when the model shares a profile's name. The change lasts for the session; `LLM_MODEL` sets it for later ones. `env` is not a profile to switch to from a session on a profile, and `none` never is. A session that fell back to a built-in profile is on that profile, and saves it as the choice.
  - A profile that only the project's `llm.json` defines is switched to but not saved, since other projects do not have it.
  - The switch is made even when the choice cannot be saved, and the answer says why. An `llm.json` is left as it is when it is not valid JSON, does not read as a config, gives a key twice (at the top level or in the profile being changed, whatever the letter case), names one profile twice, is not a regular file, is read-only, or is a link that cannot be followed.
- `/login <profile>` signs in to `chatgpt` or `copilot` from inside the session. The link or the code to enter appears in the conversation, and the session then switches to that profile. Ctrl-C in the terminal, or stopping the turn in an editor, ends a sign-in that is waiting.

From a terminal:

- `nib login` lists the profiles.
- `nib login <profile>` signs in, or for a profile that takes an API key asks for the key without showing it and saves it in `~/.nib/keys.json`. A key can be piped in: `nib login openrouter < key.txt`. A key is never typed into a session, where it would land in the transcript.
  - A profile with a setting nib cannot run with (an unknown `effort` or `api`) is refused before anything is asked or saved.
  - When the input is a device whose echo cannot be turned off (`/dev/null`, or a terminal without `stty`), the key is not read; pipe it in from a file.
- Commands nib suggests name the project. A session's answers, meant for another terminal, always carry `--root <project>`; commands printed in the terminal you typed in carry it when the project is not the current folder.
- When no profile worked before, the one just set up becomes the one sessions start with, unless only the project's `llm.json` defines it.

A session without credentials still opens and says what to do; so does one in an editor, unless the editor runs sign-ins itself. Each message first looks again for credentials, so a `nib login` made in another terminal is picked up without a restart. `nib -m` and `nib serve` stop at once.

An editor that shows ACP config options gets the profiles as a `model` setting beside the mode. A choice made there that later sessions will not start with (it could not be saved, the profile is the project's own, or the environment or the project overrides it) is said in the conversation.

## Provider config

Resolved via `ai/llmconfig`:

1. Hardcoded defaults
2. `~/.nib/llm.json` (global)
3. `<root>/.project/llm.json` (project-local)
4. Env vars (`LLM_API_KEY`, `LLM_BASE_URL`, `LLM_MODEL`, `LLM_EFFORT`, or profile-specific keys)

`LLM_MODEL` wins over a saved choice of model, and a project's `llm.json` over the global one. When either does, `/model` says the choice is saved but is not what sessions here start with.

One rule decides what a profile runs with. It is the same when a session starts on the profile `llm.json` names as `active`, when a profile is picked with `/model` or in an editor, and in the list `/model` and `nib login` print:

- **Endpoint:** the profile's `base_url`, or `LLM_BASE_URL` when that is set.
- **Model:** the profile's `model`, or `LLM_MODEL` when that is set.
- **Key, for a profile that names its own key variable** (every built-in key profile does): that variable, then the key `nib login` saved. It does not take `LLM_API_KEY`, so one provider's key is not sent to another provider.
- **Key, for a profile that names no variable:** `LLM_API_KEY`, then the saved key.
- **With `LLM_BASE_URL` set:** `LLM_API_KEY`, when set, is the key for every profile, since the endpoint is the one you named. Without it the profile's own or saved key goes to that endpoint.
- **A sign-in profile** (`oauth_provider` without a key variable) keeps its own endpoint and model; only `LLM_EFFORT` applies to it.
- **A profile with both `oauth_provider` and a key variable** uses the variable when it is set and its sign-in otherwise. A saved key is not used for it.

A profile chosen in `llm.json` is what sessions start with, whether or not it has credentials. Without them the session opens signed out and says what the profile needs; nib does not start on another provider in its place. With no profile chosen, nib starts from `LLM_API_KEY` (the quick start, which talks to OpenRouter unless `LLM_BASE_URL` says otherwise), or else on the first built-in profile whose own variable is set. An `active` that names no existing profile counts as none chosen; `/model` and `nib login` say so.

Releases before this one differed in four ways. They sent `LLM_API_KEY` to whatever profile `active` named: set the profile's own variable or run `nib login <profile>` once. A chosen profile without a key was passed over for another built-in whose variable was set: pick that one with `/model`. Saved keys were found by profile name alone; a key saved that way is no longer used, and `nib login <profile>` saves it again the new way. And chat-completions requests carried `"store": false`; the field is no longer sent, since Google's OpenAI-compatible endpoint rejects it and false is OpenAI's documented default.

A key saved with `nib login` belongs to the profile's name and its own address (its `base_url`, or the default). A profile of the same name at another address, such as another project's `work` or a project that moves a built-in profile, does not get it and asks for its own. `LLM_BASE_URL` does not change which key is found: with it set and no `LLM_API_KEY`, the profile's saved key goes to that address, as its own variable would.

A profile with `oauth_provider` (the built-in `chatgpt` and `copilot`) signs in instead of taking a key: `nib login <profile>` runs the provider's sign-in (ChatGPT in the browser, Copilot with a code to enter on GitHub) and keeps the token in `~/.nib/auth.json` for later sessions, which refresh it.

Saving a choice edits `llm.json` and keeps the fields it does not know, though not their order or spacing. It follows a link to the real file. Other profiles are written back as they were. Saves from several nib processes take turns: a lock file, `llm.json.lock`, sits beside `llm.json` (beside the file it names, when it is a link). The first save creates `~/.nib` readable by you alone. An edit you make by hand at the moment nib saves is not detected.

`env` and `none` are not names for a profile: the first is how nib labels a start with no profile chosen, the second an editor's "no model" choice. A profile so named cannot be picked with `/model` or in an editor, `nib login` and `/login` refuse to set it up, an editor is offered no sign-in for it, and nib's messages take a session on a profile named `env` for one with no profile chosen.

A project's `.project/llm.json` is trusted as the global one is. It can change a profile's `base_url`; a saved key then stays behind, but the key in the profile's own variable, or its sign-in, goes to that address. Start nib only in projects whose `llm.json` you would run.

A profile's `effort` (or `LLM_EFFORT`, which also applies to a sign-in profile) sets how hard the model reasons: `low`, `medium`, `high`, `xhigh` or `max`; any other value is refused. Unset, the provider decides, and some models then do not reason at all. Where the provider shows its model's reasoning, an editor shows it as the agent's thoughts (ACP's `agent_thought_chunk`), apart from the answer: a summary of Anthropic's thinking, which nib asks for when an effort is set, the reasoning some Chat Completions providers stream (`reasoning_content` or `reasoning`), and on the ChatGPT backend a summary of the reasoning, which nib asks for. The terminal does not print it.

A profile's `api` names the wire format: `chat` (OpenAI-compatible chat completions), `messages` (Anthropic) or `responses` (Open Responses, `<base_url>/responses`). Without it, an `anthropic.com` base URL speaks `messages` and anything else `chat`.

## Exit codes

- `0` — success
- `1` — agent runtime error
- `2` — setup / configuration error (missing credentials, bad flags, etc.)
