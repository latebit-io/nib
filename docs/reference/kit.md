# kit reference

What a caller of the `kit` module relies on, by package and symbol. The comments in the code say what each symbol does.

## kit

[New] builds an agent on the loop of [github.com/latebit-io/nib/agent]. A [Toolset] carries its tools, hooks and commands. Events come through [Agent.Subscribe].

- `NewTool`: The tool's schema and argument decoding come from the struct A.
- `NewResultTool`: A whole result can carry [Media].
- `ErrInvalidOptions`: Match it with errors.Is.
- `ErrClosed`: [Agent.Prompt], [Agent.PromptWithMessages], [Agent.Run], [Agent.Subscribe] and [Agent.Flush] return it after [Agent.Close]. Other methods stay safe to call.
- `ErrAborted`: It is the [event.AgentDone.Err] of a run that [Agent.Cancel] stopped.
- `ErrTruncated`: It is the run's error only when no OnTruncated hook takes the truncation.
- `Config`: Provider is required; everything else is optional.
- `Config.SystemPrompt`: Empty means no system message. With it empty, runs can be driven through [Agent.PromptWithMessages] instead.
- `Config.Toolset`: [Merge] combines several bundles in priority order. An earlier tool wins a name collision; later duplicates are logged and dropped at [New]. Hooks chain across the merge. Commands are concatenated and deduplicated at [command.Registry] registration.
- `Config.MaxTurns`: Hitting the cap publishes [event.AgentMaxTurns]. Zero means unlimited; a negative value is rejected. See [agent.Options.MaxTurns].
- `Config.ParallelTools`: Nil runs every call on its own. See [agent.Options.ParallelTools].
- `Agent`: It is safe for concurrent use. Drive it with [Agent.Prompt], [Agent.Reply], [Agent.Cancel] or [Agent.Run], observe it through [Agent.Subscribe], and release it with [Agent.Close].
- `New`: It returns [ErrInvalidOptions], wrapped with a reason, when cfg.Provider is nil or a tool is nil or has no name. A subscription receives events from the next publish onward. New starts a goroutine that lives until [Agent.Close]; callers must Close.
- `Agent.Subscribe`: Earlier events are not replayed. It returns [ErrClosed] on a closed agent and [ErrInvalidPolicy] for a policy it does not know.
- `Agent.Flush`: On a nil return, each event the agent accepted before the call is in every subscriber's inbox, or was dropped by that subscriber's policy. The agent itself does not accept a token, thought or usage event when it is far ahead of its subscribers, nor always an event of a cancelled run. A tool, a hook or an asker can call Flush to be sure its own [event.AgentToolCall] was delivered. It waits while a subscriber with [Block], the default for control events, has a full inbox, so the goroutine that reads a subscription must not call it. It returns ctx's error when ctx ends first and [ErrClosed] on a closed agent; neither says what was delivered.
- `Agent.Prompt`: It returns [ErrRunInProgress] when a run is active and [ErrClosed] after Close. Progress flows to subscribers; [Agent.WaitForIdle] blocks until the end.
- `Agent.PromptWithMessages`: It has the same lifecycle and errors as [Agent.Prompt].
- `Agent.Run`: See [agent.Agent.Run] for the result and error contract. Subscribers still receive the run's events. It returns [ErrClosed] on a closed agent.
- `Agent.Reply`: It returns true when the message was accepted, and false when no run is active or the reply queue is full. The reply queue holds one message.
- `Agent.ReplyMessage`: The message is taken as the person's, with role "user".
- `Agent.Cancel`: Subscribers receive an [event.AgentDone] with Success=false and Err [ErrAborted] once the loop unwinds; [Agent.WaitForIdle] blocks until then.
- `Agent.State`: Slices and maps in the result are safe to read without further synchronization. Modifying them does not affect the agent.
- `Agent.ReplaceMessages`: It returns [agent.ErrRunInProgress] if a run is active; callers must [Agent.Cancel] and [Agent.WaitForIdle] first. The slice is cloned and the caller keeps ownership of the input.
- `Agent.WaitForIdle`: Subscribers may still be reading the run's last events.
- `Agent.Close`: Close is idempotent and safe to call concurrently. It blocks until the run has unwound and every [Subscription] inbox is closed, after the final [event.AgentDone] is delivered. Afterwards [Agent.Prompt] returns [ErrClosed], [Agent.Reply] returns false and [Agent.Cancel] does nothing.
- `Plugin`: Build it directly or with [DescribeTool] / [DescribeCommand]; an artifact overrides those by implementing [Described].
- `Plugin.Name`: It is the tool function name, command name without leading slash, provider profile name or store identifier. It is stable across versions.
- `Plugin.Description`: It is derived from the artifact's existing port method when not overridden via [Described].
- `Plugin.Version`: Empty for built-ins. External plug-in packages set this to a semver string via [Described.Describe].
- `Plugin.Source`: Examples: "builtin", "mcp:<server>", ".project/commands/<file>.md", "module:foo/bar". Renderers display it when non-empty.
- `KindProvider`: The binary supplies the metadata.
- `KindContext`: Source names its origin, such as a repository's AGENTS.md.
- `KindExtension`: Its tools are listed as tools.
- `KindPlugin`: What it brings is listed under its own kinds.
- `Described`: When a concrete type implements Described, [DescribeTool] / [DescribeCommand] return the Describe() result verbatim. Otherwise the helpers derive the Plugin from the artifact's existing port method.
- `Described.Describe`: The returned value must be stable across calls.
- `DescribeTool`: If the concrete type implements [Described], its Describe() result wins, with Kind forced to [KindTool]. Otherwise Name and Description come from t.Definition().Function, Description truncated to its first sentence, and Source defaults to "builtin".
- `DescribeCommand`: A [Described] implementation overrides it, as in [DescribeTool]. Otherwise Name and Description come from the command's Definition(), and Source from Definition().Source (kind + path).
- `RenderPlugins`: Groups follow pluginKindOrder, entries are sorted by name, and empty groups are omitted. A line reads "  <name>[@version]  <description> [<source>]".
- `PromptContributor`: The interface is optional. The loop never reads it; a host collects it with [ToolPromptGuidelines].
- `PromptContributor.PromptGuidelines`: Each entry is one bullet: a sentence or two, no leading dash, no trailing newline. The slice must be stable across calls and must not vary per invocation; it may be computed at construction.
- `ShellBinder`: The interface is optional. BindShell returns a rebound copy and leaves the receiver untouched. An agent with an approval, allowlist or grant surface for shell rebinds the tool so its shell runs through that surface.
- `BindToolShell`: A tool that does not implement [ShellBinder] is returned unchanged.
- `DropPolicy`: [Block] applies backpressure. [Drop] discards the event and counts the loss in [Subscription.Drops]. Zero is Drop for tokens, thoughts and usage, else Block.
- `Drop`: It increments [Subscription.Drops] for each discarded event.
- `SubscribeOptions`: The zero value uses a buffer of 64, drops streaming events on a full inbox, and blocks control-event publication until the inbox accepts. Select [Block] for lossless streaming events, or [Drop] for best-effort control events.
- `SubscribeOptions.BufferSize`: Values below one use 64.
- `SubscribeOptions.OnStreamingFull`: It applies to AgentToken, AgentThought and AgentTurnUsage. Zero resolves to Drop.
- `SubscribeOptions.OnControlFull`: Zero resolves to Block.
- `Subscription`: Construct through [Agent.Subscribe] and release with [Subscription.Close]. Its inbox closes after Subscription.Close or parent [Agent.Close], and buffered events remain readable. Concurrent Close calls are safe. A Subscription must not be copied after first use.
- `Subscription.Events`: The channel closes after this subscription or its parent [Agent] closes and buffered events drain.
- `Subscription.Close`: It waits only for this subscription's in-flight deliveries, never another subscriber's. Close is safe for concurrent and repeated calls.
- `Toolset`: Construct with a struct literal; combine with [Merge]. The zero value is a valid empty toolset that contributes nothing when merged. Toolset is the registration unit handed to [New].
- `Toolset.Tools`: Order is preserved through Merge.
- `Toolset.Hooks`: When merged, each non-nil hook field chains with hooks from other toolsets in Merge order.
- `Toolset.Commands`: Merge does not deduplicate. A [command.Registry] owns shadowing and collisions ([command.Registry.RegisterAll]).
- `Merge`: Tools and Commands are concatenated in order. Hook functions chain sequentially. Merge does not deduplicate: tool dedup happens at [New] time and command dedup is the [command.Registry]'s. Merge is associative. The zero-value Toolset contributes nothing.

## kit/a2a

It speaks A2A v1.0. Each remote agent the person names becomes a tool, and [NewServer] serves a session as one.

- `Session`: Each agent gets a tool. Close the session when done.
- `Session.Refused`: Each carries its reason.
- `Session.Warnings`: They cover agents that failed too, such as headers sent to one over plain http.
- `Connect`: Each fetch has ten seconds. An agent that fails is recorded; the rest connect.
- `Session.Tools`: The tools come in the order the agents were named.
- `Plugins`: There is a tool row per connected agent and a line for each agent that failed or was refused.
- `EnvKey`: The value has the format of the config file.
- `Agent.Name`: The agent's tool is named ToolNamePrefix+Name.
- `LoadConfig`: A missing file is an empty list. env is the [EnvKey] value. A name both define is the environment's. A list that cannot be read is in err; the other still loads.
- `ServerConfig.Name`: Name is required.
- `ServerConfig.Token`: Token is required.
- `ServerConfig.Run`: history holds user and assistant turns and ends with the new message. Calls never overlap.
- `ServeURL`: Only an address on this machine will do. The server speaks plain http.
- `NewServer`: The card is at the well-known path and the agent answers JSON-RPC at every other path.
- `Token`: A file others may read is refused.

## kit/acp

It speaks JSON-RPC on stdin and stdout with an editor, carrying the conversation, the tool calls and the questions. It covers version 1, as far as nib uses it.

- `Commands`: The host registers it beside [command.NewHelp] and its own commands. Ending a session is the editor's to do.
- `ClientCapabilities`: A part left out is not offered.
- `AuthMethod`: A terminal method is run by the editor: the agent's own command with Args added, success by exit code.
- `MCPServer`: It is a program when Command is set, else an HTTP endpoint.
- `ContentBlock.Type`: Other types are not offered and are passed over.
- `ContentBlock.Data`: Data is base64 in JSON.
- `Location`: Path is absolute. Line starts at 1 and is left out when the call names none.
- `ErrAuthRequired`: With it in the error's chain, the editor is told the person must sign in and may offer the sign-in methods.
- `Config.AuthMethods`: A terminal method is offered only to an editor that can run it.
- `Serve`: It returns when the editor hangs up or ctx ends, after closing every session still open. Nothing else may write to out.
- `Client.Files`: It is nil unless the editor both reads and writes.
- `OpenRequest.SignIn`: It is true when the editor can run one of [Config.AuthMethods]. A host answers [ErrAuthRequired] only then; otherwise it opens the session and says what is missing.
- `Option`: It is shown beside the mode. Current is the Value of one of Choices.
- `Choice`: Description is shown with the choice, for what it needs or why it cannot be chosen.
- `SessionOptions.Options`: Nil means the mode is the only setting.
- `SessionOptions.OnOption`: It gets the id and the value the person chose. An error refuses the choice and is shown. It runs holding the session, never while a prompt runs: a choice made then is refused.
- `Session.SetOptions`: The editor is told once the session is live. Call it holding the session: inside a prompt, OnOption or posted work. Not from OnMode: both run under the session's mode lock, so it would wait forever.
- `SessionOptions.SystemPrompt`: It is needed again when a conversation continues in a new run.
- `SessionOptions.Notes`: It says what the session started without.
- `SessionOptions.OnPrompt`: It returns what to send instead, or an error to refuse the prompt. Nil sends the prompt as it came.
- `SessionOptions.OnStop`: A non-empty return is sent to the agent as the next message. active says the agent is answering such a message. Nil means none.
- `SessionOptions.Describe`: Nil shows the tool's name.
- `SessionOptions.Modes`: No modes means no choice.
- `SessionOptions.ContextSize`: Zero or less reports no usage.
- `SessionOptions.OnClose`: It is called once, after the last run has ended.
- `Session`: The server drives it. A host's commands talk to it from inside a prompt, or from work handed over with [Session.Post].
- `Session.Ask`: It is the session's [permission.Asker]. Anything but a clear yes refuses the call. The question always carries the Reason, then the whole Detail, then the Preview, each as a code block, so an editor never keeps an earlier question's text. While the session shows a run's events, a question first waits until the editor has every event sent before it. One asked by a command or a stop hook does not wait. A question whose ID is empty, already has an open question or belongs to another call gets an ID of its own. A refused call ends as failed at once. A call that no event announces ends with the prompt: completed when it was allowed, failed when the prompt was cancelled. Lines are folded at 60 columns: a part ends in `…` and the next starts with `↳`. Hidden characters are spelled out, as in `⟨U+200B⟩`, and so are bytes that are not UTF-8, as in `⟨byte FF⟩`; a tab is `⇥`. The lines of a Detail with several are numbered, and a question of more than 4 lines starts with their count. A Preview is as the policy made it: nib's file tools stop after 60 lines and say how many are left.
- `Session.Display`: It implements [command.Session]. Several lines keep their layout.
- `Session.SubmitPrompt`: It starts a new run or replies to a parked one. It implements [command.Session], for use inside a prompt.
- `Session.Quit`: A host calls it when the session cannot go on.
- `Session.Swap`: The caller closes the previous agent once Swap returns.
- `Session.SetCommands`: Nil means none.
- `Session.SetMode`: The mode is applied through OnMode and the editor is told. An unknown mode is ignored.
- `Session.Cancel`: The prompt's answer says it was cancelled. Any goroutine may call it.
- `Session.Post`: fn runs now, or when the prompt in progress ends. Any goroutine may call it.
- `Session.Close`: The host's part is released. Closing twice is harmless.
- `View.Diffs`: Toad shows only these for a call of [KindEdit], without the question's command and reason.
- `View.Plan`: The editor is sent these steps once the call succeeds, and no tool call.
- `Diff`: Old is nil for a file that is new.
- `Describer`: It is given the tool's name and the call's raw JSON arguments.
- `Tools`: It covers the file, shell and search tools and makes a to-do call the agent's plan. Any other call is shown by its tool's name. A write or an edit has no diff.

## kit/agentdef

Definitions use the `agents/<name>.md` layout. A definition is a system prompt, the markdown body, plus the model, effort, turn cap, tool grants, preloaded skills and isolation mode the child runs under. The package parses, validates and compiles permissions; it builds and runs no agent.

- `Definition.Name`: It is the frontmatter `name`, else the file basename.
- `Definition.AllowedTools`: They come from frontmatter `tools` and `disallowedTools`. Compile them with [Permissions].
- `Definition.Permissions`: It fails closed on a malformed grant.
- `Parse`: The name falls back to the file's basename. source stamps the layer.
- `LoadDir`: A missing root returns (nil, nil). Per-file errors are joined with [errors.Join] and returned alongside the definitions that did parse. Only files directly under root are scanned.

## kit/budget

[Session] holds a session's token accounting and [ParseEnvCap] parses its cap. Enforcement is kit/meter's.

- `Session.TotalCacheWriteTokens`: They are disjoint from prompt and cached tokens.
- `Session.AddUsage`: A nil usage is a no-op. Turns is not touched.
- `Session.Total`: It sums the three input categories, which [llm.Usage] documents as disjoint, and the output.
- `ParseEnvCap`: Empty, zero or negative is no cap (0). A value that is not an integer is an error.

## kit/command

A [HandlerCommand] is Go code with the [Session]. A [PromptCommand] is a text template and the only kind a markdown loader can build.

- `Definition.Name`: It must match [a-z0-9_-]+.
- `Definition.Aliases`: Each must satisfy the same character class as Name.
- `Definition.OptionalAliases`: One that another command or alias has taken, or claims later, is left out without an error.
- `Definition.Source`: It drives shadowing precedence at registration time and is shown in /help.
- `Definition.AllowedTools`: They come from the `allowed-tools` and `disallowed-tools` frontmatter. A per-command permission scope is not yet enforced. Build a matcher via [Definition.Permissions].
- `Definition.Permissions`: If either grant field is malformed the matcher permits nothing ([toolperm.DenyAll]). A command with no allowed-tools yields a matcher that permits nothing.
- `Source`: The kind drives shadowing precedence: builtin, then project, global, plugin, MCP. The path points at the origin for diagnostics.
- `Source.Path`: It is the package path for builtins, the file path for markdown and the server name for MCP. It is free-form, for diagnostics and not for programmatic dispatch.
- `SourceKind`: Higher-precedence kinds shadow lower-precedence kinds at registration time without error. Collisions within the same kind are an error.
- `SourceBuiltin`: Nothing shadows one. A file or server taking its name is [ErrReserved].
- `SourceMCP`: It has the lowest precedence.
- `SourceGlobal`: The directory is, for example, ~/.config/nib/commands/.
- `SourceProject`: The directory is .project/commands/. It shadows every kind but builtin.
- `SourcePlugin`: It ranks above MCP and below the person's own markdown. Its rank does not follow its iota position.
- `SourceKind.String`: The labels are "builtin", "mcp", "global", "project" and "plugin". Unknown values render as "unknown".
- `Command`: Concrete commands implement [HandlerCommand] (Go code) or [PromptCommand] (text template).
- `Command.Definition`: It must return a stable value across calls.
- `HandlerCommand`: Handle gets a [Session] for kit-level effects and the raw argument string. A handler that needs more takes that dependency when it is constructed.
- `HandlerCommand.Handle`: The dispatcher wraps errors in [CommandError] and surfaces them to the frontend. The handler need not wrap.
- `PromptCommand`: The dispatcher calls [Render] with the user's argument string and submits the returned prompt through [Session.SubmitPrompt] as if the user had typed it. A PromptCommand has no access to Session.
- `PromptCommand.Render`: A template engine that fails returns a non-nil error, which the dispatcher wraps in [CommandError].
- `Poster`: The work runs on the session's own loop. A command that waits on something outside hands the rest back this way.
- `NewHelp`: /help is the only command kit ships; the consumer brings the others, /clear and /quit included.
- `ValidName`: Both cases are accepted; a caller that needs a canonical form lowercases before storing. The parser, [Registry.Register] and the markdown loader all use this rule.
- `ErrUnknownCommand`: It is returned wrapped in [CommandError].
- `ErrTurnInFlight`: [Registry.Dispatch] returns it, wrapped in [CommandError], when a [WithBusyCheck] probe reports an agent turn in flight.
- `ErrInvalidCommandShape`: It is returned wrapped in [CommandError].
- `ErrCollision`: [Registry.Register] returns it for the same name and source kind as an existing entry. Cross-kind shadowing is silent.
- `ErrReserved`: It is returned wrapped in [CommandError] when a command from a file or server takes a built-in command's name.
- `CommandError`: The error is a sentinel of this package or a handler's error. Frontends use [errors.Is] against the sentinels.
- `CommandError.Name`: For an unknown command it is the name the user typed. For a handler error it is the registered command's canonical name.
- `DispatchOption`: [WithBusyCheck] refuses dispatch while the agent has a turn in flight.
- `WithBusyCheck`: Dispatch then returns [ErrTurnInFlight] wrapped in [CommandError]. The probe is called once per Dispatch, before the command runs. It applies to PromptCommand dispatch too.
- `Registry`: It is safe for concurrent List and Dispatch, and Register serializes against itself. The zero value is unusable: construct with [NewRegistry].
- `Registry.Register`: A higher-ranked kind replaces a lower one and a lower one is ignored, except over a builtin ([ErrReserved]). The same kind, an invalid name or a clashing alias is an error. No command is removed.
- `Registry.RegisterAll`: A builtin that fails ends the call with err. A file or server command that fails is returned in skipped, and the others still register.
- `Registry.List`: The result is a consistent snapshot: a concurrent [Register] cannot interleave.
- `Registry.Dispatch`: matched is false when input is not a slash command, and the caller forwards it unchanged. A matched command that fails returns a [*CommandError]. Dispatch is safe for concurrent calls; serializing handlers is the frontend's responsibility.
- `Session`: Frontends implement Session and the [Registry] passes it through [Registry.Dispatch]. It holds only operations every kit consumer can implement; a command needing more lives in the frontend's package and captures its dependencies at construction.
- `Session.Display`: The frontend decides how.
- `Session.SubmitPrompt`: PromptCommand uses this path, and a HandlerCommand may. It returns an error when the frontend cannot accept the prompt, such as when the agent is shutting down or none is attached.

## kit/command/loader

It also fills in a command's arguments. It cannot build a HandlerCommand: a markdown file never changes session state.

- `MarkdownCommand`: Rendering substitutes the user's argument string into the template body via [Substitute]. Construct it with [Parse] for a single file or [LoadDir] for a whole directory.
- `MarkdownCommand.Render`: It never returns an error. A missing positional argument renders empty.
- `Parse`: kind stamps Definition.Source.Kind. Frontmatter between `---` lines is optional; without it the whole body is the template and the name comes from the filename. It errors on an unreadable file, malformed YAML or an invalid name.
- `LoadDir`: A missing root returns (nil, nil). A file that fails does not abort the load: its error is joined into err ([errors.Join]) and the commands that parsed are still returned.
- `Substitute`: $ARGUMENTS becomes args verbatim, $@ the [strings.Fields] tokens joined by single spaces, and $N the Nth token from 1, or empty. Quoting and escapes are not honored. Substitution is single-pass: a result is not re-expanded.

## kit/compact

Results already sent once are cut to a head, and in a long conversation older ones to a line. The transcript is not changed.

- `Trimmer`: The mark moves only when the history is too long again, or when asked. Most requests send earlier messages unchanged.
- `New`: A nil exempt exempts none.
- `Trimmer.Now`: Each result sent so far is reduced to a line.

## kit/contextfile

It renders them as a system-prompt section that marks them as reference data, not instructions.

- `MaxBytes`: A larger file is rejected, not truncated.
- `Load`: It is [LoadChain] for a working directory that is the root.
- `LoadChain`: The nearest file comes last. A file that cannot be used is reported in err, and the usable ones are still returned.
- `Plugins`: Each entry is named by its path under root.
- `Prompt`: The section is a statement of how far to trust them, then each file in its own <project_instructions> element. It is empty when files is empty.

## kit/contracttest

[Provider], [Tool] and [ToolWrapper] take a constructor and run each claim as a subtest.

- `Provider`: Stream(ctx, nil, nil) on a fresh provider must succeed and end in a Done=true event. Subtests check the channel closes on completion and on cancel, nothing follows Done=true, and Stream is safe concurrently. Each subtest constructs a new provider.
- `Tool`: Definition() must return a stable schema with a non-empty Function.Name and Type="function". Execute() must return a [kit.ToolResult] with IsError=true on malformed argument JSON, not panic, and be safe to call concurrently. Tool-specific success paths are not verified.
- `ToolWrapper`: The interfaces are [kit.ShellBinder], [kit.PromptContributor] and [kit.Described]. wrap receives a fixture tool implementing all of them and must return the wrapped [kit.Tool].

## kit/dyncontext

A directive is an inline !`cmd` or a fenced ```! block, replaced by its command's output when the artifact is invoked. A [toolperm.Matcher] gates every command: one whose grants do not permit `Bash(<command>)` is replaced with a visible `[blocked: …]` marker and never executed. A [Runner] executes the commands.

- `Expand`: Executable ```! blocks are processed first, then inline !`cmd` directives everywhere except inside normal code fences. A nil matcher denies everything. A nil runner turns every otherwise-permitted directive into an error marker.
- `ShellRunner`: The command runs in its own process group and is killed at the timeout ([proc.Run]). An agent with a shell gate replaces it with its bash tool (kit.ShellBinder). See [NewShellRunner].
- `NewShellRunner`: A non-positive timeout uses [defaultRunTimeout].
- `ShellRunner.Run`: It implements [Runner]. The command runs under a timeout and its output is capped at [maxRunOutput]. A zero-value ShellRunner uses [defaultRunTimeout].

## kit/editor

The editor has the project's files open. Text is read as the editor has it, unsaved changes included, and written through it. A frontend implements the port; tools import this package.


## kit/elicit

An outside party, such as an MCP server, asks during a call: a flat form or a page to open. The package is the port between that party and a frontend, which imports only this.

- `Page`: It is for what must not pass through the client, such as a password.
- `Result.Content`: It is set for an accepted form.
- `Asker`: It is a callback: the call waits on it.
- `Field`: A field is a text, a number, a yes or no, or a choice from a list.
- `ParseFields`: Fields come in name order.
- `Field.Parse`: It checks the answer against the schema. An option may be given by value, label or number from 1; several are separated by commas.

## kit/event

It holds the [Event] interface and the lifecycle event types shared by every kit-based agent. A specialization adds its own domain events that implement [Event] and flow on the same channel. The marker method [Event.Event] is exported, so types declared outside this package can join the channel.

- `Event`: The marker method does nothing. Frontends consume the channel and type-switch on the concrete type.
- `AgentTurnStart`: It follows a prompt, a reply to a waiting run or a tool batch.
- `AgentThought`: It carries only what the provider shows, and is not part of the answer.
- `AgentDone.Success`: A policy stop is the turn cap or a tool terminate. It is false when the run was aborted, failed or truncated. A layer above the kit may clear it.
- `AgentDone.FinalText`: It counts text of this run since the last reply. A turn that broke off mid-stream counts with the text it streamed.
- `AgentDone.Err`: When Reason is aborted it is the cause the run was cancelled with: kit.ErrAborted for Cancel, a deadline, or the caller's own. It is nil when the run reported none, whatever Success says.
- `EndCompleted`: A run that waits for replies never completes; it ends another way.
- `RunUsage`: The total is always complete, even when a subscriber lags.
- `AgentToolCall`: It is emitted before execution.
- `AgentToolCall.CallID`: It is empty when the publisher does not track calls.
- `AgentToolResult`: Calls that ran together report as each one finishes. A call cut short by a cancelled run, or refused before it ran, may have no result event at all.
- `AgentToolResult.Args`: A hook may have rewritten those its [AgentToolCall] carried, or blocked the call.
- `AgentWaiting`: The agent finished its turn. Its goroutine is blocked until Reply() is called.
- `AgentMaxTurns`: [AgentDone] follows with Success true.

## kit/eventbus

Fan-out is synchronous. The package also manages the lifecycle of subscriptions.

- `IsStreaming`: It must be safe for concurrent calls. A nil classifier treats every event as control.
- `Bus`: Construct with [New]. Bus methods are safe for concurrent use. Publication order is preserved within one publisher; concurrent publishers may interleave.
- `New`: isStreaming resolves default delivery policies. A nil classifier treats every event as control.
- `Bus.Subscribe`: Earlier events are not replayed.
- `Bus.Publish`: It follows each subscriber's policy and returns once every delivery finishes, preserving per-publisher order. A blocked inbox never delays another subscriber's delivery or Close. It returns without delivery after the bus closes.
- `Bus.PublishContext`: Drop policy remains non-blocking. It returns [ErrClosed] after the bus closes.
- `Bus.Close`: Each subscription closes after its in-flight deliveries finish. Close is idempotent.
- `SubscribeOptions`: The zero value uses a buffer of 64, drops streaming events on a full inbox, and blocks control-event publication until the inbox accepts.
- `SubscribeOptions.BufferSize`: Values below one use the default.
- `Subscription`: Construct through [Bus.Subscribe] and release with [Subscription.Close]. A Subscription must not be copied after first use.
- `Subscription.Events`: It closes after the subscription or its bus closes, once buffered events have drained.
- `Subscription.Close`: It interrupts the subscription's blocked deliveries and closes the inbox after in-flight deliveries finish. Close is idempotent.

## kit/extension

An extension is a named bundle of tools, hooks, prompt text and cleanup, built per session by a factory a binary registers.

- `Extension`: It is as its factory built it. The name and description live on its [Spec].
- `Extension.Toolset`: A command whose kind is not [github.com/latebit-io/nib/kit/command.SourceBuiltin] stops it starting.
- `Extension.Reporter`: It is told while the extension is on.
- `Extension.Close`: It is nil when the extension holds nothing.
- `Env.Permission`: An extension registers a policy for each of its tools, saying what to show the person or that the tool only reads. Nil means the session has no gate.
- `Env.Editor`: File tools read and write text through it. Nil means the disk.
- `Env.ServerLists`: They are in the code extension's format. The person's own list wins.
- `NewRegistry`: A spec without a name or factory, or a repeated name, is an error.
- `Registry.Specs`: It is safe on a nil Registry, which offers none.
- `Registry.Select`: These are the defaults and those s enables, without those it disables; disabling wins. A name the registry does not know is an error.
- `Restrict`: With an allow list, only the tools it grants are kept. In either case none it denies outright is kept.
- `Switches`: A level is configuration, a session's flags, or a command in a running session.
- `Switches.Then`: Where both name an extension, the later level decides.
- `DefaultSwitchesPath`: It is extensions.json in the user's config directory.
- `LoadSwitches`: The file has the form {"enable": ["a"], "disable": ["b"]}. A missing file switches nothing.

## kit/extension/code

Language servers answer where things are defined and used, and every change to a file comes back with the problems now in it.

- `ConfigFile`: It is in the user config directory and has the form {"servers": {"<language>": {"command", "args", "extensions"}}}.

## kit/extension/patch

It uses the patch format OpenAI's models are trained on.


## kit/extension/todo

The list is for a longer task, and an editor shows it as the agent's plan.


## kit/extension/workspace

It lets an agent work on a project's files. The file tools are confined to the project.


## kit/frontmatter

It parses the `---` … `---` header convention for both the slash-command loader (kit/command/loader) and the skill loader (kit/skill).

- `Split`: out must be a non-nil pointer to a struct with yaml tags. Without a frontmatter block, or with an unclosed fence, the whole content is the body and out is untouched. Only malformed YAML is an error.
- `StringList`: A scalar is kept as a single element, and a sequence decodes element-wise. An empty or absent field yields a nil slice.

## kit/headless

It starts the agent on a prompt, drains its events and reports the outcome as a [Result].

- `Agent`: A kit.Agent satisfies it.
- `Agent.Cancel`: It is safe to call with none active.
- `Result.Summary`: It is capped at 10 MB.
- `Result.Errors`: A cancelled context's error is among them, and a run that ends failed has one.
- `Runner`: It is not for concurrent use.
- `Runner.Run`: It returns when the run ends, yields for a reply, or ctx is cancelled. A prompt the agent refuses is an error in the result.

## kit/hookmap

Plugin hook matchers are regexes written against Claude Code tool names. [Matches] tests a group's matcher against both the nib tool name and its Claude Code alias: a matcher written either way fires. The package does no I/O.

- `CCName`: The lookup is case-insensitive. ok is false for a tool with no Claude Code counterpart, whose hook groups match by nib name only.
- `NibName`: The lookup is case-insensitive. ok is false when Claude Code names a tool nib has no builtin equivalent for.
- `Matches`: The group is tested against both the nib tool name and its Claude Code alias; a match on either fires it. An empty matcher matches every tool. Name resolution is case-insensitive; the matcher regex is honored as authored.

## kit/hookrun

The hook gets the event as JSON on stdin, runs under a timeout with capped output, and its decision is read as Claude Code reads it. kit/pluginhooks decides when hooks run.

- `Input`: It has Claude Code's shape. Fields that do not apply to the event are left out.
- `Input.Source`: Source is set for SessionStart and Reason for SessionEnd.
- `Result`: It is read the way Claude Code reads it.
- `Result.Reason`: It is surfaced to the agent on Deny.
- `Result.Context`: It is additionalContext, or plain stdout from a clean run.
- `Result.Stop`: The hook asks with "continue": false. StopReason is the text to show.
- `Result.UpdatedInput`: It replaces the call's own input whole (updatedInput). It is nil when the hook gives none.
- `Result.UpdatedOutput`: The model is given it in place of the tool's output (updatedToolOutput). It is nil when the hook gives none.
- `Result.ExitCode`: It is -1 if the process never ran.
- `Result.Err`: A failure is a spawn error, a timeout, or an exit code other than 0 and 2. Such a failure fails open: Decision is Proceed.
- `Runner`: The zero value is usable: default timeout, the process's directory and environment.
- `Runner.Timeout`: A value of zero or less uses [defaultTimeout]. A hook's own Timeout, when set, takes precedence.
- `Runner.Env`: It is added before the hook's own.
- `Runner.Run`: in is sent as JSON. Exit 2 blocks, with stderr as the reason. Exit 0 proceeds and may print a JSON decision. Any other exit is an error that does not block.

## kit/hookspec

It only parses, validates and evaluates matchers; it runs nothing. A hooks file maps an [Event] to a list of [Group]s, each with a tool-name matcher and the [Hook]s to run. Other hook types than `command` are parsed and preserved, but only command hooks are [Hook.Runnable].

- `Event`: The constants are the Claude Code event names nib recognizes. An unrecognized event in a hooks file is preserved but never emitted by the engine.
- `PreToolUse`: A command hook may deny the call.
- `Notification`: The matcher matches the notification type, such as [PermissionPrompt].
- `Command`: It is the only type nib runs.
- `HTTP`: It is parsed but not run.
- `Hook`: It runs when its group's event fires and matcher matches. Only the fields relevant to Type are meaningful.
- `Hook.Command`: It preserves the authored form: a bare string runs via the shell, an argv array runs without one (see [CommandSpec]).
- `Hook.Args`: No shell is used.
- `Hook.Timeout`: Zero means the caller's default.
- `Hook.Runnable`: Only a command hook with a non-blank command is runnable.
- `CommandSpec`: The form is a bare shell string, run via the shell, or an argv array, run directly. The form round-trips through [Config.Marshal].
- `CommandSpec.Parts`: It is a single shell string when Shell is true and argv tokens when Shell is false.
- `CommandSpec.UnmarshalJSON`: A string is the shell form and an array is argv.
- `CommandSpec.Blank`: It is blank with no parts, or with a blank first part: the shell string, or the program for argv. A blank command is rejected at parse and is never [Hook.Runnable].
- `Group.Matcher`: Empty or "*" matches every tool. Names (letters, digits, _ - and spaces) separated by | or , match exactly. Anything else is an unanchored regex.
- `Group.Matches`: See [Group.Matcher]. A Group not produced by [Parse] compiles its matcher on first use; an invalid pattern never matches.
- `Config.Marshal`: The shape is `{"hooks": {...}}`, indented. The compiled matcher is not serialized.
- `Config.Unsupported`: These are unknown events and non-command hook types. Command hooks under known events are omitted.
- `Parse`: A matcher given as an object, the `{ "if": [...] }` form, is rejected with an error.

## kit/lsp

It runs one server per language, started on first use. Documents are synced with their full text, and positions are converted to the server's encoding.

- `Position`: The line is 0-based. The column is 0-based and counted in runes.
- `Location`: Its column is exact for a file the client has synced, and in the server's own units otherwise.
- `Symbol`: Depth is its nesting in a document's outline.
- `Client`: Its methods are safe for concurrent use. Close ends every server.
- `New`: A file goes to the first of servers that serves its extension. No server starts until used.
- `Client.Drop`: It does nothing when the server is not running or does not have the file open.
- `Client.References`: The declaration is included.
- `Client.WorkspaceSymbols`: When path is "", every running server is asked.
- `Client.Diagnostics`: settled means the result is for this text. Otherwise, on a timeout, it is the last reported, and none if path changed or closed meanwhile.
- `Load`: The file has the form {"servers": {"<language>": {...}}}. A missing file is an empty list.

## kit/mcp

It wraps the official Go SDK, which speaks revision 2026-07-28 and falls back to 2024-11-05 through 2025-11-25, over stdio or Streamable HTTP.

- `ErrClientClosed`: The connection is gone after [Client.Close], or when a server process has exited.
- `ToolInfo.ReadOnly`: Unset means the tool may change something.
- `ToolResult`: Text is the content rendered as text and Images the pictures in it. IsError is the server's isError flag, set when the tool reports a failure the transport did not have.
- `Client`: Create it with [NewStdioClient] or [NewHTTPClient], then call [Client.Initialize].
- `NewStdioClient`: A command that cannot be found fails here.
- `Client.Initialize`: A stdio server that exits on the first question gets a new process and the earlier handshake.
- `Client.Server`: It is empty before [Client.Initialize].
- `Client.Watch`: onChange is called on the SDK's goroutine and must not block. Changes announced before Watch are passed to it at once.
- `Client.CallTool`: The isError flag is dropped and images are only named in the text. Callers that need either use [Client.CallToolResult].
- `Client.CallToolResult`: isError means the tool reported a failure; err means the call failed. A question the server asks on the way goes to the asker ([Client.SetAsker]).
- `Client.Close`: A stdio server is killed after a grace period; an HTTP session is ended. Further calls return [ErrClientClosed]. Calling Close again does nothing.
- `Origin`: It decides whether the server may start without being asked for.
- `Server.Command`: A path with spaces in it is one program, not a program and its arguments.
- `Server.URL`: A server has a Command or a URL.
- `Server.ClientID`: Empty means the client registers itself.
- `Server.Scope`: It is set for a server read from a file a person can change with [Lists].
- `ErrUntrusted`: It is in the chain of [Refusal.Err] for a project server that only lacks the person's approval.
- `Config`: The servers that may start are sorted by name.
- `ConfigSource`: Its servers are named plugin_<Plugin>_<server>. Plugins that share a name each use ID.
- `DiscoverOptions.ProjectDir`: Empty skips it.
- `DiscoverOptions.TrustProject`: It is off by default.
- `DiscoverOptions.Trust`: It is asked about the bytes that are then parsed.
- `DiscoverOptions.User`: They win a name over the others. They can come from [ParseSpec] on an environment variable.
- `DiscoverOptions.UserFile`: It is read after User. Empty skips it.
- `Discover`: Sources are read in that order, and a name already taken is refused. A file that cannot be used is reported in err and the rest still load.
- `NewServer`: target is a URL or a program, and args are the program's. kind is its transport, or "" to take it from target.
- `ParseSpec`: Entries are "name=command args" or "name=https://endpoint", separated by semicolons. source labels the result. A bad entry does not stop the rest.
- `UserConfigName`: It is in nib's directory. It holds one list for every project, and one for each project by itself.
- `Lists.Add`: A server a session would refuse, or a name the list already has, is an error.
- `Lists.Remove`: With no scope, name is taken out of the one list that has it.
- `Client.SetAsker`: Without one, every question is answered as dismissed.
- `NewHTTPClient`: [Client.Initialize] makes the connection. Plain http is allowed; [Connect] warns when credentials would go over it to another network.
- `LoginRequiredError`: A session only uses sign-ins [Login] kept.
- `TokenStore`: The file is the person's alone.
- `OpenTokenStore`: The file is created on the first sign-in.
- `LoginOptions.Notify`: The messages include the address to open by hand when no browser opens.
- `LoginOptions.Timeout`: Zero means five minutes.
- `Login`: The sign-in is kept in store, replacing an earlier one only once the new one is granted. A server that never asks returns [ErrNoLoginNeeded].
- `Session`: Close it when the agent is done.
- `Session.Warnings`: They cover servers that failed or not, such as credentials sent to one over plain http.
- `Failure`: A server is one that did not start; a tool or prompt is one that could not be offered.
- `ConnectOptions.Tokens`: Nil means none: a server that asks for a sign-in fails to start.
- `Connect`: A server that fails is recorded in [Session.Failed]; the rest still run. The caller owns the returned Session and must Close it.
- `Session.Tools`: It returns every server's tools, and the resource tools when a server has resources.
- `Session.Watch`: onChange runs on a goroutine of its own, after the change was listed again. A change listed before Watch is reported at once. The caller rebuilds from [Session.Tools].
- `Session.SetAsker`: Each question names the server that asks.
- `Session.Prompt`: Each server's instructions are in an element it cannot close. Empty when no server gave any.
- `Session.Close`: Safe on a nil Session.
- `Plugins`: It lists what each server offers, each server that failed, and each definition cfg refused.
- `ToolNamePrefix`: The server and the server's own tool name follow it.
- `ReadOnlyTool`: The declaration is the server's word: a host acts on it only for a server the person chose to run.
- `ToolName`: Characters a provider would reject are replaced.
- `TrustStore`: Approval is tied to the file's content: a changed [ProjectConfigName] has to be approved again.
- `OpenTrustStore`: The file is created on the first [TrustStore.Approve].
- `TrustStore.Trusted`: A project without the file reports false.
- `TrustStore.Approve`: It returns what the file then allows. A project without the file is an error.

## kit/meter

It sits between an agent and its provider. It counts the tokens a session uses, stops the session at a budget, and lets the provider be replaced while the agent lives.

- `ErrBudgetExceeded`: It is in the chain of the error that refuses a request once the session has used its token budget.
- `New`: limit is the session's budget in tokens of any kind; zero or less means none.
- `Provider.Set`: A request in flight finishes on the old one.
- `Provider.Stream`: Usage is counted before the final event is passed on. Once the budget is used up it refuses the request, which ends the run.
- `Provider.Branch`: Requests to p count in this session, budget included.
- `Provider.MaxTokens`: Zero when the provider has no output limit.
- `Provider.SetMaxTokens`: It does nothing for a provider without an output limit to set.

## kit/nib

The base agent is the default set of kit blocks (skills, AGENTS.md, MCP, plugins, extensions) behind explicit options. [kit.New] stays the minimal constructor underneath.

- `Options`: Only Dir is required; every other zero value leaves that part out or at its default.
- `Options.Dir`: Its repository root is the project root that skills, AGENTS.md and .mcp.json load from.
- `Options.Toolset`: Its tools come first.
- `Options.MCP`: An empty ProjectDir means the project root; its servers still need the person's approval.
- `Options.MCPTokens`: Nil means a server that asks for one does not start.
- `Options.A2A`: Each one reached becomes a tool.
- `Options.Plugins`: Their skills load; a trusted plugin's MCP servers, hooks and agents load too. Nil means none.
- `Options.Transcript`: The log ([pluginhooks.Dispatcher.SetTranscript]) is in a file named by SessionID. Leave it off where one assembly serves unrelated runs.
- `Options.ProviderFor`: Nil means a subagent that names its own model or effort cannot start.
- `Options.Limits`: The zero value is the default.
- `Options.Editor`: The extensions' file tools read and write text through it.
- `Limits.NoTrimming`: Results already seen are not cut and older ones are not reduced.
- `Limits.TokenBudget`: Zero or less means no budget.
- `Assembly`: It holds what a session runs with and the manifest that describes it. Close it when done.
- `Assembly.Warnings`: An example is a file that could not be loaded. The host decides how to show them.
- `Assembly.Permission`: A frontend switches its mode and sets who is asked ([permission.Gate.SetAsker]).
- `Assembly.Hooks`: The tool-call hooks are in Toolset; a frontend calls the rest (Prompt, Stop). It is never nil-unsafe.
- `Assemble`: A block that fails is recorded in [Assembly.Warnings] and left out. err is for no directory, or an extension name nobody registered.
- `Assembly.SwitchPlugin`: It applies to this session at once and to those after it. known is false when no plugin has the id. Toolset and SystemPrompt change: an agent built before must be rebuilt.
- `Assembly.Compact`: It takes effect on the next request. It reports false when trimming is off.
- `Assembly.Switch`: It then rebuilds Toolset, SystemPrompt and Plugins. Skills, files and MCP servers are kept. An agent built before a change must be rebuilt with [Assembly.Agent].
- `Assembly.Extensions`: The list is in registration order. A frontend reads this, not the manifest text.
- `ProjectRoot`: The ancestor may be dir itself. With none it returns dir.
- `Assembly.Agent`: The Assembly still owns the blocks: close the agent first, then the Assembly. From the first agent, the extensions' reporters are told what the agent does.
- `Assembly.SetProvider`: It applies from the agent's next request on. The conversation and the token count carry over.
- `Assembly.SetAsker`: Without one, every question is answered as dismissed.
- `Assembly.WatchServers`: onChange is called on a goroutine of its own. The host then calls [Assembly.Refresh] and rebuilds its agent when no run is active.
- `Assembly.Refresh`: An agent built before must be rebuilt.
- `Assembly.StartSession`: source is a value such as "startup". What the hooks add joins the system prompt of agents built after.
- `Assembly.EndSession`: reason is a value such as "other". The reporters are released first, a question being told finished; no Notification hook runs after the plugins' cleanup.
- `ResolveProvider`: The credentials are the OAuth token or saved API key it signs in with. The Resolved comes back even with an error. A start the untrusted project file reroutes ([llmconfig.Config.Diverted]) comes back without credentials and with that error, which wraps [llmconfig.ErrUntrusted]; [UseProfile] is not held back. A profile chosen in llm.json is what it returns, with or without credentials. With none chosen, or one that does not exist, it returns the LLM_ variables' settings or the first built-in whose own variable is set.
- `LoginOptions.Notify`: It gives the address to open, or the code to enter. A code sign-in cannot run without it.
- `SignIns`: These are the profiles that take a sign-in and not an API key.
- `Login`: profile is resolved for dir. The token is kept where [ResolveProvider] finds it. A profile that uses an API key, or one a session would refuse, is an error.
- `Profiles`: Each profile is resolved as a session starting on it would be ([llmconfig.ResolveNamed]), with its sign-in or saved key attached.
- `ProfileState.Active`: It marks the profile llm.json chooses, or with none chosen the built-in a session falls back to. No profile is marked when sessions start from the LLM_ variables alone.
- `ProfileState.Fault`: An unreadable credentials store, or a setting [llmconfig.Resolved.Validate] refuses. Empty when the profile only lacks credentials.
- `UseProfile`: It resolves the profile as [Profiles] does. When its credentials cannot be read, the Resolved comes back with the error. An unknown name returns nil and an error naming the profiles. A Copilot sign-in whose profile sends it anywhere but https://*.githubcopilot.com is refused with an error, which [Profiles] shows as the Fault.
- `StartProfile`: Like [UseProfile], but held as [ResolveProvider] is: a profile the untrusted project file reroutes comes back without credentials, with an error wrapping [llmconfig.ErrUntrusted]. One configuration read decides both.
- `SaveKey`: The key goes to keys.json under the profile's name, URL query-escaped, then @ and its own address (its base_url, or the default; LLM_BASE_URL does not count), where [ResolveProvider], [UseProfile] and [Profiles] find it. A profile of that name at another address does not get it, nor does the profile itself while LLM_BASE_URL points elsewhere. A key saved under the bare profile name by earlier releases is not used. A sign-in profile, an unknown name and a profile named env are refused.
- `KeyEndpoint`: The address [SaveKeyAt] binds a key to: the profile's base_url, or the default, trailing slashes trimmed. The same refusals as [SaveKey].
- `SaveKeyAt`: It refuses, saving nothing, when the profile's address is no longer endpoint, as when llm.json changed while the key was typed.
- `OutputStyle`: When in use, they are part of the system prompt.
- `OutputStyle.Forced`: It is set only for a trusted plugin's style that asks for it.
- `Assembly.SetOutputStyle`: The name "" chooses none. A forced style stays in use whatever is chosen. The system prompt changes: the host gives the session a new agent.

## kit/permission

A call runs unasked in the autonomous mode, and by asking the person in the approve mode. The decision is deterministic: no model takes part in it.

- `Autonomous`: It is the default. Tools keep whatever refusals of their own they have.
- `Deny`: The model is told and can try something else.
- `AllowAlways`: It stops asking for the rest of the session.
- `Check.Skip`: It is for a call that changes nothing.
- `Check.Detail`: It is, for example, the command or the path.
- `Check.Reason`: Empty for an ordinary call.
- `Check.Scope`: Calls with the same tool and scope are not asked about again. Empty means this tool, always.
- `Check.Preview`: It returns something such as a diff, shown in lines under the question. It is called only when the person is asked. It is optional.
- `Asked`: A tool with no policy gets it. The detail is the raw JSON arguments, uncut.
- `Request.CallID`: A frontend that shows calls puts the question with the right one.
- `Request.Preview`: It is set when the call's policy shows it.
- `Asker`: The run waits on it.
- `Watcher`: The func it returns is called once the question is answered or given up.
- `Gate`: A session's gates share the mode, who is asked and what was allowed, which is kept for the session only. Each gate has its own policies.
- `New`: It has nobody to ask yet.
- `Gate.Overlay`: Its policies start as a copy of g's and stay apart. Mode, asker and "always" answers are g's session's, for both alike.
- `Gate.SetAsker`: Without one, every call that would be asked about is refused.
- `Gate.OnAsk`: Nil tells nobody.
- `Gate.Register`: A tool with no policy is asked about, showing its arguments in full.
- `Gate.Ask`: The question is one that is not the gate's own, such as a plugin hook's, asked in either mode. Without a detail of its own or from the tool's policy, it shows the arguments in full. asked is false when the session has nobody to ask.
- `Gate.Approved`: The call has the same ID, tool and arguments, and is still running. A tool with a refusal of its own lifts it for such a call and no other.
- `Gate.Hooks`: They end each approval with its call, whether the tool used it or not.

## kit/pluginhooks

Hooks run around tool calls (as [kit.Hooks]), on a submitted prompt, when the agent or a subagent stops, and when a session starts and ends.

- `Source.Env`: It holds the plugin's root and data directories, under nib's names and Claude Code's.
- `FromPlugins`: A plugin that is not trusted runs none, and the caller says so. A file that cannot be used is reported; the rest load.
- `Dispatcher`: A nil *Dispatcher runs nothing.
- `Asker`: asked is false when the session has nobody to ask.
- `Dispatcher.SetMessenger`: The note is for the person and comes with the plugin it came from. Without a messenger it is logged.
- `Dispatcher.SetAsker`: Without one such a call is refused.
- `New`: Hooks run in dir (CLAUDE_PROJECT_DIR), for the session named sessionID.
- `Dispatcher.SetSources`: A transcript asked for while there were none starts now.
- `Dispatcher.Hooks`: PreToolUse runs before each call, and PostToolUse after one that ran. It returns none when no hook is about tools and no transcript is kept.
- `Dispatcher.Prompt`: It returns the prompt to send, with any context the hooks added. A hook that blocks, or ends the work, returns a [*BlockedError].
- `Dispatcher.SessionStart`: source is why the session starts, such as "startup".
- `Dispatcher.SessionStartOf`: It is for a plugin switched on while the session runs.
- `Dispatcher.Stop`: A block returns its reason, to send next; ending the work ("continue": false) wins over that. active says the agent is going on because of a block.
- `Dispatcher.SubagentStop`: The subagent is of type agentType. The hooks run for their side effects.
- `Dispatcher.Notification`: kind is a type such as permission_prompt. The hooks run for their side effects: they cannot block anything.
- `Dispatcher.SetTranscript`: The log has the shape of Claude Code's transcript and is named to every hook. The file is made now; logs long left behind are swept.
- `Dispatcher.Close`: Safe on a nil dispatcher and more than once.

## kit/pluginstore

A plugin is fetched once, its source and resolved commit recorded, converted to nib-native artifacts, and tracked for re-sync. What the converter cannot honor is recorded in [ConvertReport.Unsupported]. [InstalledPlugin.Trusted] gates shell-bearing artifacts at load time. The store root holds registry.json, store/<id>, converted/<id>, data/<id> and .marketplaces/<n>.

- `Store.EnsureBundled`: It installs the plugin named name, trusted, when none of that name is installed, and replaces its earlier copy when version is newer. A copy from elsewhere is left alone.
- `ClaudePlugins`: It returns none, and no error, where Claude Code is not.
- `InstallSource`: The word is a source as [ParseSource] reads it, or else a plugin Claude Code has installed.
- `ConvertReport`: Each unsupported entry names a component and why nib cannot run it.
- `Convert`: It reads the default component locations. It is pure file transformation: no network, no execution. What it cannot convert is recorded in the report's Unsupported list.
- `StyleMeta.Forced`: It is Claude Code's force-for-plugin. A host honours it only for a trusted plugin.
- `Vars`: A runtime-only variable, such as user config not yet supplied, is absent and is reported as unresolved.
- `Vars.PluginRoot`: It is the nib equivalent of ${CLAUDE_PLUGIN_ROOT}.
- `Vars.PluginData`: The directory is persistent. It is the nib equivalent of ${CLAUDE_PLUGIN_DATA}.
- `Vars.ProjectDir`: It may be empty at import time and is then left unexpanded.
- `Fetcher`: dest is an empty directory the caller owns. The pin is a commit SHA for git sources and empty for local ones. Implementations must not touch any path outside dest.
- `DefaultFetcher`: It copies a local directory or a Claude Code plugin, and clones git sources, which covers the github shorthand. npm is not yet supported.
- `Manifest`: Unknown fields are ignored.
- `Manifest.Version`: It is absent when the plugin is pinned by commit SHA.
- `ReadManifest`: A plugin without a manifest is reported by a wrapped [os.ErrNotExist], distinct from one that does not parse.
- `MarketplaceEntry.Source`: A bare relative-path string and a typed object both decode into the normalized [Source].
- `MarketplaceEntry.UnmarshalJSON`: A bare string is a marketplace-relative path. An object is mapped by its inner "source" discriminator.
- `Store.AddMarketplace`: Its member plugins can then be installed by name. Re-adding a marketplace refreshes its fetched copy.
- `Store.InstallFromMarketplace`: A relative plugin source in the catalog is resolved against the marketplace's fetched directory. Remote sources are installed directly.
- `InstalledPlugin`: It records where the plugin came from and the exact commit it resolved to, and the user's enabled, trusted and config state, which survives updates.
- `InstalledPlugin.ID`: It is stable, and is derived from the plugin name and, when installed from one, the marketplace.
- `InstalledPlugin.Renamed`: It is zero for a plugin written for nib.
- `InstalledPlugin.Trusted`: It survives re-sync and is asked for again only when the source identity changes.
- `InstalledPlugin.UserConfig`: It survives re-sync.
- `Registry`: It is not safe for concurrent mutation. The owning [Store] serializes access.
- `SourceLocal`: It is copied verbatim, and its resolved pin is empty.
- `SourceGit`: Ref selects a branch, tag or commit. The resolved pin is the checked-out commit SHA.
- `SourceGitHub`: It is expanded to an HTTPS git URL at fetch time.
- `SourceNPM`: It is not implemented. A marketplace that lists one round-trips.
- `SourceBundled`: No field locates it. The host's [Fetcher] supplies it.
- `SourceClaudeCode`: The plugin is one Claude Code has installed on this machine. The pin is the version it has there.
- `Source`: Only the fields relevant to Type are populated; the rest stay zero. It is a value type and round-trips through JSON.
- `Source.Subdir`: Empty means the repo root.
- `Source.Ref`: It applies to git sources. Empty means the remote's default branch.
- `GitSource`: An empty ref means the default branch.
- `Source.Validate`: It does not touch the network or filesystem.
- `ParseSource`: The word is an existing path with ~ and $VARS expanded, a git URL containing "://" or "git@", a path starting with . or /, or a GitHub "owner/repo".
- `Store`: It owns the registry ledger and the on-disk layout. It serializes mutations, so concurrent installs and updates cannot corrupt the ledger.
- `DefaultDir`: It is [EnvDir] as given, else "plugins" in nib's directory under the user's config directory.
- `New`: The directory is created on first write.
- `Store.ConvertedDir`: The converter writes it on install.
- `Store.DataDir`: It is preserved across updates and removed only on uninstall.
- `InstallOptions.Name`: When empty the name is read from the fetched manifest. It is required when the plugin ships no manifest.
- `Store.Install`: Reinstalling a plugin with the same derived ID replaces its source tree and keeps the user's enabled and userConfig state and its data directory. A conversion failure leaves any prior install intact.
- `Store.Update`: The new tree is swapped in only if the resolved pin changed. User state and the data directory are preserved. Local sources have no pin and always report changed. A failed update leaves the existing install untouched.
- `Store.Remove`: The source, converted and data directories are deleted. Removing an unknown plugin is a no-op.
- `Store.List`: The slice is a copy.
- `ActivePlugin.LSPConfigPath`: It is in the code extension's own format.
- `ActivePlugin.Trusted`: The code is its hooks, MCP servers, shell skills and agents.
- `Store.ActivePlugins`: Disabled plugins are omitted. A returned path may not exist: a plugin without commands has no commands directory.
- `Store.ImportReport`: It reads the persisted report and runs no conversion.

## kit/presence

Tools such as a terminal multiplexer implement [Reporter]. A [Tracker] works out whether the agent is working, blocked on the person or idle, and reports it to them.

- `State`: The zero value is no state yet. A higher state needs the person sooner.
- `Status.Asked`: The same question told again keeps its number.
- `Status.Message`: It is one line and safe to show.
- `Reporter`: Its calls come one at a time. Report gets the latest status only, so a slow reporter delays only itself.
- `Reporter.Report`: ctx ends when the reporter is removed, and the call ends with it.
- `Reporter.Release`: The session waits for Release, so it must hand off work that may hang and never wait on it.
- `AskReporter`: Each question put to the person is told once and in order, where Report keeps to the latest status. A question still untold when the reporter is removed is not told.
- `Tracker`: Once started, it reports to each reporter from a goroutine of the reporter's own. A nil Tracker tracks nothing. Close it when the session ends.
- `Tracker.Add`: The returned func releases r and waits for that.
- `Tracker.Start`: Until Start, reporters are told nothing, and a reporter told nothing is not released. A session calls it once it has an agent.
- `Tracker.Follow`: The returned func replaces the agent followed before, whose late events change nothing. The agent starts idle. A turn starting means working; a wait for a reply or the run's end means done.
- `Tracker.Ask`: The agent stays blocked until the returned func is called. With several questions waiting, the newest is reported.
- `Tracker.Close`: A second call does nothing.

## kit/proc

A process runs in its own process group, is killed on timeout or cancel, and has bounded output. [Run] takes a shell command. [Exec] takes a program and arguments, which are never parsed.

- `DefaultGraceAfterCancel`: It applies after a context cancellation kills the process group.
- `Request`: The command is always interpreted by `sh -c`.
- `Request.Shell`: Callers may use pipes, redirection, command substitution, env assignments and chained commands. An empty Shell yields [ErrEmptyCommand] before any process is started.
- `Request.Dir`: Empty means the caller's current directory.
- `Request.Timeout`: A zero or negative value falls back to [DefaultTimeout].
- `Request.HeadCap`: Zero values use [DefaultHead] and [DefaultTail].
- `Request.Env`: Nil inherits the parent's environment.
- `Result.Output`: It is captured through a [HeadTailWriter]. The middle is collapsed into a marker line when total output exceeds HeadCap + TailCap.
- `Result.ExitCode`: A value of -1 means a timeout or context cancellation signalled the process before it exited normally.
- `Result.TimedOut`: A parent-context deadline shorter than Timeout surfaces as Cancelled instead. When TimedOut is true the process group has been signalled, and Output may contain partial data.
- `Result.Cancelled`: It is true for an explicit ctx cancel and for a parent-supplied deadline that expired before this package's own timeout.
- `Result.StartErr`: It covers exec lookup and fork failures and is disjoint from ExitCode.
- `Run`: It always returns a Result: check [Result.StartErr] for fork or exec failures and [Result.TimedOut] for timeout kills. It is safe to call from multiple goroutines; each call gets its own subprocess and capture buffer.
- `Command.Name`: Args are its arguments, passed as they are. An empty Name yields [ErrEmptyCommand].
- `Exec`: It has the same process group, cancel, grace period and bounded output as [Run]. No argument is ever parsed.
- `HeadTailWriter`: It keeps the first HeadCap bytes and the last TailCap bytes and discards the middle. Output that fits within HeadCap is not truncated.
- `NewHeadTailWriter`: It keeps the first headCap bytes and the last tailCap bytes. A zero or negative argument is replaced by [DefaultHead] or [DefaultTail] respectively.
- `HeadTailWriter.Write`: It is safe for concurrent use.
- `HeadTailWriter.String`: Without truncation it returns the head only; otherwise the head, a collapse marker and the tail. Call it after the process has exited, when no writes are concurrent.
- `Group`: Call it before cmd starts. [KillGroup] then reaches whatever cmd starts in turn.
- `KillGroup`: cmd must have been started after [Group]. A group that is already gone is not an error.

## kit/repl

It gives a prompt, streamed output, a way to stop a run, replies while it works, and slash commands. It is a session without a TUI.

- `REPL.Ask`: It is the session's [permission.Asker]. Unlike every other method it is called from the agent's goroutine, and hands over to the loop.
- `REPL.Elicit`: It is the session's [elicit.Asker]. Like [REPL.Ask] it is called from another goroutine and hands over to the loop.
- `Options.SystemPrompt`: It is needed again when a conversation continues in a new run.
- `Options.In`: Its end ends the session.
- `Options.Commands`: Nil means none.
- `Options.Interrupt`: It stops the active run, or ends the session when no run is active. Nil means no interrupts.
- `Options.OnPrompt`: It sees the prompt before the agent does. An error refuses the prompt. Nil sends it as typed.
- `Options.OnStop`: A non-empty return is sent to the agent as the next message. active says the agent is answering such a message. Nil means none.
- `REPL`: [REPL.Run] drives it on one goroutine. Commands call its methods from inside that loop.
- `REPL.Run`: It returns when the input ends, the person quits, or ctx is cancelled. A run still active at the end of input is allowed to finish. The caller closes the agent afterwards.
- `REPL.SubmitPrompt`: The text starts a new run, replies to a parked one, or is queued behind the work in progress. It implements [command.Session].
- `REPL.Post`: The loop runs fn while the agent is not working. Any goroutine may call Post. After the session ends it does nothing.
- `REPL.Swap`: The caller closes the previous agent once Swap returns.
- `REPL.SetCommands`: Nil means none.

## kit/skill

The model selects a skill from its one-line description, which is always advertised; the body enters context only when the skill is invoked. Shell-bearing skills ([Skill.NeedsShell]) load too: the hosting agent rebinds their shell onto its own bash gate ([kit.ShellBinder]). A plugin's shell skill loads only when the plugin is trusted; see [DiscoverWithPlugins].

- `Load`: A missing root returns (nil, nil). Per-skill errors are joined with [errors.Join] and returned alongside the skills that parsed. Only immediate subdirectories are scanned; one without SKILL.md is skipped, and files directly under root are ignored.
- `Plugins`: The entries are each loaded skill tagged with its source layer, each refused untrusted plugin shell or fork skill, and each shadowed skill. Callers skip [ToolNamePrefix]-named tools in their generic tool loop and append these.
- `ResourceToolName`: It does not carry [ToolNamePrefix].
- `Skill.ResourceNote`: The note is appended to the skill's instructions on activation. It names the skill's directory and lists its bundled files without reading them. readTool names the tool that reads one. It is empty when there are no files.
- `Skill.ReadResource`: name is relative to the skill directory. A path that leaves it, through ".." or a symlink, is refused.
- `ResourceTool`: The tool is named [ResourceToolName] and only reads the skill's bundled files. A fork skill's child agent gets it.
- `Source`: Project-local skills shadow user-global ones of the same name; see [Merge].
- `SourcePlugin`: It has the lowest precedence of the three: a project or global skill of the same name shadows it.
- `Skill`: The zero value is not a valid skill; construct one with [Load].
- `Skill.Name`: It is the frontmatter `name`, else the containing directory's basename. The advertised tool name is "skill_" + Name.
- `Skill.Description`: It is always advertised.
- `Skill.AllowedTools`: A non-empty entry naming shell execution marks the skill script-bearing; see [Skill.NeedsShell].
- `Skill.DisallowedTools`: Its grants are denied even if otherwise allowed. Deny wins; see [Skill.Permissions].
- `Skill.Dir`: Bundled files are listed and read from it. [Load] stamps it.
- `Skill.Source`: [Load] stamps it.
- `Skill.PluginID`: It is empty for project and global skills. A [SourcePlugin] shell skill loads only if its plugin is trusted. [DiscoverWithPlugins] stamps it.
- `Skill.Context`: Empty injects the body as prompt instructions. "fork" runs the skill as a child agent, which the host turns into a spawn tool ([Skill.IsFork]).
- `Skill.Agent`: It applies when Context is "fork". Empty forks an agent built from the skill itself.
- `Skill.IsFork`: It is true for frontmatter `context: fork`.
- `Merge`: Layers are passed highest-precedence first, as in Merge(project, global). The first occurrence of a name wins, within a single layer too; any later skill of that name is returned in shadowed.
- `Skill.NeedsShell`: Plugin-imported shell skills load only when their plugin is trusted ([DiscoverWithPlugins]). Project and global ones load and rely on the hosting agent's bash gate. Matching is by whole token, not substring.
- `Skill.Permissions`: If either grant field is malformed, the matcher permits nothing ([toolperm.DenyAll]). A skill with no allowed-tools likewise yields a matcher that permits nothing.
- `ToolNamePrefix`: A prefixed skill tool cannot shadow a built-in tool.
- `SharedProjectDir`: [ProjectDir] shadows it by name.
- `SharedGlobalDir`: It returns ("", false) when the home directory cannot be resolved. [GlobalDir] shadows it by name.
- `EnvGlobalDir`: Project skills are unaffected.
- `GlobalDir`: It returns ("", false) when the user config directory cannot be resolved. The default is "skills" in nib's config directory; [EnvGlobalDir] overrides it.
- `Result`: It holds the adapted tools and the skills that loaded, were refused or were shadowed. Loaded[i] corresponds to Tools[i].
- `Result.Skipped`: The reason is logged.
- `Result.Shadowed`: A project skill shadows a global one.
- `Result.Forking`: Each runs as a child agent: no prompt tool is made, and the host turns it into a spawn tool. A plugin's skill is here only when the plugin is trusted.
- `Discover`: Project skills come from [ProjectDir] and [SharedProjectDir], user skills from [GlobalDir] and [SharedGlobalDir]; [Merge] merges them. Skills that parsed are returned even with an error.
- `PluginSkillSource`: The directory holds an enabled plugin's converted skills. The trust gate keys on the plugin id.
- `TrustFunc`: A nil TrustFunc means no plugin is trusted.
- `DiscoverWithPlugins`: Plugin skills are the lowest-precedence layer ([SourcePlugin]); a same-named project or global skill shadows them. A plugin's shell-bearing skill loads only when trusted reports true for its plugin. Nil pluginSkills and nil trusted reproduce [Discover].

## kit/subagent

There is one tool per agent definition, named agent_<name>, and one per forked skill. The child gets only the task, the session's tools and gates, and returns its answer.

- `Host`: Each function is called when a child starts.
- `Host.Provider`: model and effort are the definition's; "" means the session's own.
- `Host.Tools`: The child's own grants narrow them. They must not include the delegation tools themselves.
- `Host.Skills`: Skills is optional. It serves an agent that preloads skills.
- `Host.Resolve`: A grant like Read(src/*) is checked on the result. Resolve is optional: without it the path is only cleaned.
- `Host.Worktree`: The returned function is called when the child is done and says what became of the worktree. Worktree is optional: without it, an agent asking for one is left out.
- `AgentTools`: A definition the host cannot run as asked is left out and its reason returned.
- `ForkTools`: The skill's instructions become a child's task, with the tools the skill allows.
- `Discover`: The project's definitions (.project/agents) load first, then the person's, then the plugins'. A name already taken keeps the first. A directory that cannot be read is reported and the rest still load.
- `EnvGlobalDir`: It applies only when set non-empty. A project's own agents are unaffected.

## kit/toolperm

The grants are Claude Code style: the allowed-tools and disallowed-tools of commands, skills, agents and hooks. The package is pure: parsing and matching only.

- `Rule`: Arg == "" matches any argument, as in a bare grant like `Read`. A non-empty Arg is a glob matched against the invocation's argument string, such as the bash command or a file path.
- `Rule.Tool`: It is matched case-insensitively.
- `Rule.Arg`: `*` matches any run of characters, including path separators. `?` matches one.
- `Rule.String`: The form is "Tool" for a bare grant and "Tool(arg)" when an argument glob is present. It round-trips with [ParseRule], modulo whitespace normalization.
- `Strings`: It returns nil for an empty set.
- `ParseRule`: Whitespace around the tool name and inside the parentheses is trimmed. A token with an opening but no closing parenthesis, or an empty tool name, is an error.
- `ParseField`: The value is a single string, separated by whitespace or commas, or a list of strings. Globs may hold spaces and commas inside their parentheses. Invalid rules are returned as a joined error alongside the rules that parsed.
- `Matcher`: Deny wins. With no allow rules, as in the zero value, [Matcher.Allows] permits nothing while Admits and PermitsArg restrict nothing. See [DenyAll].
- `New`: Argument globs are compiled here. A glob that fails to compile never matches.
- `DenyAll`: It refuses whichever method asks.
- `Matcher.Admits`: With an allow list, only a tool it names is offered. In either case, none it denies outright is offered.
- `Matcher.Allows`: Deny rules take precedence: one matching deny rule blocks the call regardless of the allow set. Otherwise the call is permitted only if some allow rule matches; an empty or non-matching allow set denies.
- `Matcher.PermitsArg`: A deny rule always blocks. A tool the allow set never names is permitted. An allow list that scopes the tool, as in `bash(git *)`, restricts it to matching arguments. A deny-only grant blocks only the matching arguments.
- `Matcher.HasArgRules`: Allow and deny rules both count: any rule naming the tool with a non-empty Arg.
- `HasShellControl`: The operators are those that chain, pipe, background or substitute commands. Callers matching rules against shell commands must treat a true result as unmatched. An operator inside quotes is also flagged.

## kit/tools/bash

Commands run inside a project root with an output cap, a timeout, and guards that refuse destructive or write-bypassing commands. Any kit agent can register it.

- `Tool`: Commands come from the LLM. The guards deterministically block the highest-risk shapes: in-place edits, recursive deletes, search-tool invocations and history-rewriting git operations. The timeout stops runaway processes.
- `ApprovalManaged`: The file-write and destructive guard classes no longer hard-block inside Execute. Without this option those classes hard-block. Do not set it unless every command passes through an approval gate first.
- `ApprovedBy`: approved reports that the person allowed that very call. Without the option, or when it says no, the guard refuses such commands.
- `CommandOf`: It reads the arguments as Execute reads them and returns "" when there is none.
- `ArgsOf`: The arguments are in the form Execute reads. It is the counterpart of [CommandOf].
- `Tool.Execute`: The result also carries the exit code.
- `Tool.PromptGuidelines`: It satisfies kit.PromptContributor structurally.
- `GuardClass`: Search bypasses are always hard-blocked. The file-write and destructive classes are approval-eligible: an external approval surface (see [ApprovalManaged]) may propose them to the developer instead of refusing outright.
- `GuardSearch`: It is always hard-blocked.
- `GuardFileWrite`: It covers redirects, sed -i and tee. A redirect or tee may write only to a path that begins with /tmp/ or /dev/ in the command's text and has no part `..` and no pattern in it. A path with a variable, a substitution, a brace list, a backslash or an unpaired quote in it is refused when the command also has a part `..`, since that may end up in the path. The word after cd, pushd or -C, unless it nests substitutions, a `..` where a command begins, `$$` and `$(date +FORMAT)` do not count. A part of only dots and variables is refused when it begins with a dot, as in /tmp/.$name, has more than one dot, or joins variables while the command sets a value to `.`. For tee, an unquoted substitution that begins with cat, date, echo or printf is refused, as every word it prints is a file; one with a separator such as `|` in it is not. The guard keeps a model to the edit tools and is not a sandbox. It does not see a value from outside the command, blanks in a variable, a link in /tmp, quotes misread after an unpaired one, a tee called another way, or a write by cp, mv, an interpreter or any other program. It is approval-eligible.
- `GuardDestructive`: It covers rm -rf and git push, checkout, reset --hard and clean -f. It is approval-eligible.
- `GuardClass.Reason`: It is empty for classes that never reach a prompt: none and search.
- `Classify`: It also returns that guard's LLM-facing message, or (GuardNone, "") when the command passes them all. Search is checked first, then file-write, then destructive.

## kit/tools/files

The tools are read, write, edit, glob and list. Confinement is [os.Root]'s: no path or symlink reaches outside the root.

- `Tools.PreviewEdit`: It takes the call's raw arguments and changes nothing. A call that would fail says why.
- `Changed`: They are the path an edit or a write names, and a patch's added, updated and moved-to files. It returns nil for any other tool, or arguments that do not parse.
- `Removed`: They are a patch's deleted files and those it moves away. It returns nil for any other tool.
- `Tools`: Close it when the session ends.
- `Through`: Text the person has not saved is seen. The tools still decide what may be reached. Nil leaves them on the disk.
- `New`: Relative paths in calls resolve against dir, the working directory, which must be root or inside it.
- `Tools.Text`: The file is named as a tool call names it and read as read_file reads it.
- `Tools.Abs`: The file is named as a tool call names it and must be inside the project.
- `Tools.Shown`: A path inside the project is shown relative to the working directory; any other is returned as it is.
- `PathOf`: It returns "" when the arguments do not parse.
- `Resolve`: The path is taken from dir. The result is relative to root and slash-separated. It is found as a write finds its file, link by link.
- `Tools.PreviewPatch`: It shows each file's diff under its name.
- `PatchEdit`: Each change is the text it takes out and the text it puts in.
- `PatchEdits`: A moved file appears under both its names. It returns nil when the arguments do not parse. A deleted file has no edits.
- `PatchFiles`: Deleted and moved files are included. It returns nil when the arguments do not parse.
- `Tools.Search`: It is a [search.SearchFunc]. Paths in the results are relative to the working directory. The root argument is unused.

## kit/tools/search

kit carries no search engine of its own. An agent registers whatever backend fits, such as ripgrep or LSP workspace symbols.

- `ErrIncomplete`: It is in the chain of the error a [SearchFunc] returns beside valid results.
- `SearchFunc`: Results returned with an [ErrIncomplete] error are still shown.
- `Tool.PromptGuidelines`: It satisfies kit.PromptContributor structurally.

## kit/tools/todo

The list is the steps of a longer task. The model keeps it up to date and a front end shows it as the agent's plan.

- `Status`: The values are ACP's plan statuses.
- `Tool`: It keeps nothing: a front end reads the list from the call, and the model from its own history.
- `Parse`: A list the tool would refuse is an error.

## kit/truncation

The unfinished tool calls are refused, the limit is raised where the provider allows it, and the turn is tried again.

- `Hooks`: limit, when not nil, is the output limit to raise before a retry, usually the provider itself.
