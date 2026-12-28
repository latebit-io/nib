# agent reference

What a caller of the `agent` module relies on, by package and symbol. The comments in the code say what each symbol does.

## agent

The loop owns the conversation, dispatches tool calls and emits lifecycle events. Applications add their tools via [Tool] and their behavior via [Hooks].

- `Options`: Every field other than Provider is optional.
- `Options.Events`: A non-nil channel must be drained until AgentEnd: control events wait for the reader, streaming ones drop. Nil is enough for a host that only uses [Agent.Run].
- `Options.SystemPrompt`: It is prepended to every run's transcript. Empty means no system message.
- `Options.Tools`: The agent advertises each tool's Definition() to the LLM and routes tool calls to Execute(). Tools share the agent's lifetime.
- `Options.MaxTurns`: Zero means unlimited. At the cap the run emits [event.MaxTurnsReached] and ends with a well-formed transcript, after [Hooks.OnMaxTurns] has run.
- `Options.OneShot`: The run ends once a turn has no tool calls and no steering or follow-up is queued; it does not park. [Hooks.BeforePark] and [event.AgentParked] are skipped and [Agent.Reply] returns false.
- `Options.ParallelTools`: Admitted tools run together when the model calls several in a row. Hooks stay serial: BeforeToolCall for the whole batch first, AfterToolCall as each call finishes. Results keep call order.
- `Options.Hooks`: A nil hook is skipped.
- `Agent`: Drive it with [Agent.Prompt] and [Agent.Reply] and the events channel, or call [Agent.Run]. Methods are goroutine-safe. Hooks must not block forever.
- `ErrInvalidOptions`: Returned when Options is missing a required field or holds a nil tool, an empty tool name or a duplicate tool name.
- `ErrRunInProgress`: Callers must Abort the existing run, and optionally WaitForIdle, before starting a new one.
- `ErrClosed`: Returned by [Agent.Prompt], [Agent.PromptWithMessages] and [Agent.Run] once [Agent.Close] has been called.
- `ErrAborted`: It is the run's [event.AgentEnd.Err] and matches context.Canceled.
- `New`: Returns ErrInvalidOptions wrapped with a specific reason when validation fails. Provider and every tool must be non-nil, tool names non-empty and unique, and MaxTurns not negative (zero means unlimited).
- `Agent.Prompt`: Returns [ErrRunInProgress] when a run is active; [Agent.Abort] it first. Progress flows through the events channel; [Agent.WaitForIdle] blocks until the run completes. Cancelling ctx is equivalent to [Agent.Abort]. Hooks and tools receive a child context of ctx.
- `Agent.PromptWithMessages`: The agent copies messages; the caller may change its slice afterwards. An empty slice is rejected with [ErrInvalidOptions]. Like [Agent.Prompt], it returns [ErrRunInProgress] when a run is active, ctx cancellation unwinds the loop, and [event.AgentEnd] signals completion.
- `Agent.Run`: The [event.AgentEnd] is filled in even when err is non-nil. err is its Err (the failure, or the cause of an abort), or why the run never started.
- `Agent.Reply`: It reports whether the follow-up was accepted. It is refused when no run is active, the run is one-shot, or an earlier reply is still queued; the queue holds one.
- `Agent.ReplyMessage`: The message is taken as the person's: its role is "user".
- `Agent.Abort`: The run ends with [event.EndAborted] and [ErrAborted] once the loop unwinds; [Agent.WaitForIdle] blocks until then.
- `Agent.Close`: The refusal is permanent and no run can start behind the abort. Close does not wait: follow it with [Agent.WaitForIdle].
- `Agent.ReplaceMessages`: Returns [ErrRunInProgress] if a run is active: [Agent.Abort] and [Agent.WaitForIdle] first. msgs is cloned; the caller keeps its slice. Nil starts the next run from a clean slate. The next [Agent.PromptWithMessages] overwrites the transcript again.
- `Agent.State`: Safe to read without further synchronization. Its slices and maps are copies. What the messages hold (tool calls, images) is shared and must not be changed.
- `Agent.WaitForIdle`: The run, if any, has unwound when its [event.AgentEnd] is delivered and the loop goroutine is gone. A new run can be started sooner, as soon as AgentEnd is on its way.
- `Hooks`: Every field is optional; a nil hook is skipped. Hooks run synchronously on the agent's goroutine; long-running work should be dispatched off the hook's call stack.
- `Hooks.BeforeToolCall`: It fires after the LLM emits the tool call. Setting BeforeToolCallResult.Block blocks execution; the loop then emits a synthesized error tool-result and the LLM sees the rejection.
- `Hooks.AfterToolCall`: It runs before the result goes to the LLM and can override Content / IsError or end the run. Never two at once; calls that ran together come in the order they finished.
- `Hooks.TransformContext`: Return the possibly modified slice; nil means use the input as-is.
- `Hooks.SteeringMessages`: Nil or an empty slice means nothing is pending.
- `Hooks.FollowUpMessages`: They are not injected mid-run; they trigger a fresh continuation.
- `Hooks.BeforePark`: It fires after FollowUpMessages returns no messages and before the loop parks. A nil hook makes the loop emit a zero-value AgentParked. It is never called on a one-shot agent ([Options.OneShot]), which ends the run.
- `Hooks.OnTruncated`: Retry=true appends Messages and continues; the truncated tool calls are never executed. Retry=false appends Messages and ends the run silently; the hook must emit the user-facing error. A nil hook ends the run with a "provider truncated response" error.
- `Hooks.OnMaxTurns`: Non-empty messages are appended and the model gets one last turn without tools. That turn is never retried.
- `BeforeToolCallResult`: Non-zero fields override or block; the zero value lets execution proceed.
- `BeforeToolCallResult.Block`: The loop emits a synthesized error tool-result that the LLM observes.
- `BeforeToolCallResult.Reason`: An empty Reason yields a generic "tool blocked" message.
- `BeforeToolCallResult.Args`: The tool and AfterToolCall see these arguments. The model's own message is left as written. Ignored when Block is true.
- `AfterToolCallResult`: Each pointer field, when non-nil, replaces the corresponding part of the finalized result. Nil leaves that field as the tool returned it.
- `AfterToolCallResult.Media`: &Media{} takes the result's images out.
- `AfterToolCallResult.Terminate`: The run stops only when every finalized tool result in the batch sets this to true.
- `TruncationInput.Assistant`: It is already appended to the transcript when the hook is invoked; messages the hook returns follow it. ToolCalls, if any, carry possibly-partial argument JSON; the hook must not execute them.
- `TruncationInput.ToolCalls`: Equivalent to Assistant.ToolCalls. Chat-completion transcripts require a tool-role reply for every entry before the next assistant turn; hooks that retry must include those replies in [TruncationResult].
- `TruncationInput.Consecutive`: This one is included: 1 for the first after a complete response.
- `TruncationResult`: The zero value (Retry=false, Messages=nil) ends the run without appending anything.
- `TruncationResult.Retry`: Messages are appended first. False ends the run after appending Messages.
- `TruncationResult.Messages`: Typically a tool-role rejection for each pending tool call plus an optional user-role nudge. Empty or nil is allowed; the loop continues with the transcript as the hook left it.
- `ErrTruncated`: The provider cut the run's output short and no [Hooks.OnTruncated] was set. With a hook the run ends truncated without an error unless the hook emits one.
- `State`: Returned by [Agent.State]. Mutating the slices or maps does not affect the agent.
- `State.LastError`: Empty when there is none.
- `Tool`: It is a schema for the model and the logic behind it. A tool admitted by [Options.ParallelTools] may run concurrently and must guard its own state. kit/contracttest checks tools.
- `Tool.Execute`: The result is fed back to the LLM. The agent does not interpret Result.Content beyond passing it as the tool message body.
- `ToolResult.IsError`: The LLM still sees Content.
- `NewTool`: See [llm.SchemaFor] for the schema. Arguments are validated and decoded before run; an error from either reaches the model. Panics if A has no schema.
- `NewResultTool`: An error from run is the result instead.

## agent/event

The events describe what the loop is doing: starting a run, finishing a turn, streaming text, executing a tool. They carry no application knowledge. Applications consume the stream and translate it into their own event vocabulary.

- `Event`: The family is closed at the package boundary.
- `AgentStart`: A run is one Prompt invocation.
- `AgentEnd`: It waits for the consumer, however slow; a closed agent gives up on it after 5s. By the time it arrives the agent accepts the next run.
- `AgentEnd.FinalText`: It is the last non-empty text the model wrote in this run since the last reply; empty when it wrote none. A turn that broke off mid-stream counts with the text it had streamed, which Messages lacks.
- `AgentEnd.Err`: It is the error the run reported (see [Error]) or, when Reason is aborted, the cause its context was cancelled with: agent.ErrAborted, a deadline, or the caller's own. Nil when it reported none.
- `EndCompleted`: Only a one-shot run (Options.OneShot in the agent package) completes. A parking agent never completes; its runs end by one of the other reasons.
- `EndAborted`: The context is cancelled by Agent.Abort or by the caller's context. Errors that follow the cancel are not emitted.
- `EndTerminated`: Every tool result of the batch asked the run to stop, with AfterToolCallResult.Terminate in the agent package.
- `EndTruncated`: The provider ran out of output budget and the turn was not retried. An [Error] precedes unless a truncation hook ran.
- `RunUsage`: The total is always complete, also when the consumer lags and [TurnUsage] events are dropped. Token fields sum those of [llm.Usage].
- `TurnStart`: A turn is one assistant response, possibly followed by tool calls. A run consists of one or more turns.
- `TurnEnd`: It follows the finalized assistant message and the execution of all tool calls in that message.
- `MessageStart`: Emitted before the first token arrives.
- `MessageUpdate`: Emitted many times per assistant message.
- `ThinkingUpdate`: The reasoning is only what the provider shows and is not part of the message.
- `MessageEnd`: The final content and tool calls are now available.
- `ToolStart`: Emitted before the tool's Execute method is invoked.
- `ToolStart.CallID`: The model's own ID. One already taken in the turn gets `_2`, `_3` and so on added, in events, hooks, tools and the transcript alike. A later turn may use the same ID again. It is empty when the model gave none.
- `ToolEnd`: It follows AfterToolCall's handling of the result. Calls that ran together report as each one finishes, so their ToolEnds can arrive in any order.
- `ToolEnd.Args`: A hook may have rewritten those its [ToolStart] carried, or blocked the call.
- `TurnUsage`: Zero when the provider returned no usage.
- `TurnUsage.PromptTokens`: It is 0 if unavailable.
- `Error`: It is any error that cannot be represented as a tool error or recovered through silent retry.
- `MaxTurnsReached`: The cap is Options.MaxTurns in the agent package. [AgentEnd] follows, after one closing turn when the OnMaxTurns hook asks for it.
- `MaxTurnsReached.Turns`: Always equal to the configured maximum.
- `AgentParked`: Emitted when a turn finished with no tool calls, steering or follow-up queued, just before the loop awaits the next user message, in stream order after the parking turn's MessageUpdate and MessageEnd. [Hooks.BeforePark] fills Finished.
- `AgentParked.Finished`: Supplied by [Hooks.BeforePark]. False when the hook is unset.
