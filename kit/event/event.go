// Package event defines the generic agent → frontend event vocabulary
// shared across every kit-based agent. Coding, research, ops, or any
// other specialization layered on the kit imports this package for the
// [Event] interface and the lifecycle event types it owns; specializations
// add their own domain events that also implement [Event] and flow on
// the same channel.
//
// The interface uses an exported marker method ([Event.Event]) so types
// declared outside this package can join the channel — the price of
// extensibility is that the marker is positively opt-in rather than
// package-sealed.
package event

// Event is the marker interface every type sent on a kit agent's event
// channel implements. The marker method does nothing; types add it to
// declare "I am an event." Frontends consume the channel and type-switch
// on the concrete type to render or react.
type Event interface {
	// Event marks the type as a kit agent event. No-op.
	Event()
}

// --- Streaming + lifecycle events ---

// AgentTurnStart signals the agent is starting a model turn: the run is
// at work, after a prompt, a reply to a waiting run or a tool batch.
type AgentTurnStart struct{}

// AgentToken delivers streaming text from the LLM.
type AgentToken struct {
	// Text is the text delta from the LLM stream.
	Text string
}

// AgentThought delivers the model's reasoning as it streams, as far as
// the provider shows it: for a person to follow, not part of the answer.
type AgentThought struct {
	// Text is the reasoning text delta.
	Text string
}

// AgentDone signals the agent loop has finished.
type AgentDone struct {
	// Success is true when the run completed or stopped by policy (turn
	// cap, tool terminate); false when it was aborted, failed or truncated.
	// A layer above the kit may clear it for reasons of its own.
	Success bool
	// Reason says why the loop ended.
	Reason EndReason
	// Usage totals the run's turns.
	Usage RunUsage
	// FinalText is the last non-empty text the model wrote in this run
	// since the last reply: the answer, with earlier narration superseded.
	// A turn that broke off mid-stream counts with the text it streamed.
	FinalText string
	// Err is the error the run reported or, when Reason is aborted, the
	// cause it was cancelled with: kit.ErrAborted for Cancel, a deadline, or
	// the caller's own. Nil when it reported none, whatever Success says.
	Err error
}

// EndReason says why a run ended; see [AgentDone.Reason].
type EndReason string

const (
	// EndCompleted: a one-shot run finished with nothing left to do. A
	// run that waits for replies never completes; it ends another way.
	EndCompleted EndReason = "completed"
	// EndAborted: the run was cancelled, by Cancel or the caller's context.
	EndAborted EndReason = "aborted"
	// EndError: the run failed; an [AgentError] carries the cause.
	EndError EndReason = "error"
	// EndMaxTurns: the turn cap was reached; [AgentMaxTurns] precedes.
	EndMaxTurns EndReason = "max_turns"
	// EndTerminated: every tool result of a batch asked the run to stop.
	EndTerminated EndReason = "terminated"
	// EndTruncated: the provider ran out of output budget and the turn
	// was not retried.
	EndTruncated EndReason = "truncated"
)

// RunUsage totals the provider-reported usage of every turn in a run.
// Unlike [AgentTurnUsage] events, which are dropped when a subscriber
// lags, the total is always complete.
type RunUsage struct {
	// Turns is the number of LLM turns that ran to their end.
	Turns int
	// ToolCalls is the number of tool calls the model requested.
	ToolCalls int
	// PromptTokens is the fresh (uncached) input tokens.
	PromptTokens int
	// CompletionTokens is the output tokens.
	CompletionTokens int
	// CachedTokens is the input tokens served from cache.
	CachedTokens int
	// CacheWriteTokens is the input tokens written to the cache.
	CacheWriteTokens int
}

// AgentError carries an error from the agent.
type AgentError struct {
	// Err is the error message.
	Err string
}

// AgentToolCall signals the agent is invoking a tool.
// Emitted before execution so the frontend can show what the agent is doing.
type AgentToolCall struct {
	// Name is the tool name (e.g., "search_project", "read_file").
	Name string
	// Args is the raw JSON arguments for the tool call.
	Args string
	// CallID identifies the call; its [AgentToolResult] carries the same
	// one. Empty when the publisher does not track calls.
	CallID string
}

// AgentToolResult signals a tool call finished. Calls that ran together
// report as each one finishes. A call cut short by a cancelled run, or
// refused before it ran, may have no result event at all.
type AgentToolResult struct {
	// CallID is the [AgentToolCall.CallID] of the call that finished.
	CallID string
	// Name is the tool name, as in the call's [AgentToolCall].
	Name string
	// Args are the call's arguments at its end: a hook may have rewritten
	// those its [AgentToolCall] carried, or blocked the call.
	Args string
	// IsError is true when the tool reported a failure.
	IsError bool
	// Output is the text the model is given as the call's result.
	Output string
}

// AgentWaiting signals the agent finished its turn and is waiting for user input.
// The frontend should enable the input prompt so the developer can continue
// the conversation. The agent goroutine is blocked until Reply() is called.
type AgentWaiting struct {
	// Finished is true when a BeforePark hook said the work is all done,
	// so a frontend can tell that from "your turn to reply".
	Finished bool
}

// AgentMaxTurns signals the run stopped at the configured turn cap. A
// policy stop, not a failure: [AgentDone] follows with Success true.
type AgentMaxTurns struct {
	// Turns is the number of LLM turns taken since the last user input.
	Turns int
}

// --- Token usage ---

// AgentTurnUsage reports the provider-reported token use of one turn.
type AgentTurnUsage struct {
	// Turn is the 1-indexed turn number within this agent run.
	Turn int
	// PromptTokens is the provider-reported total input tokens (0 if unavailable).
	PromptTokens int
	// CompletionTokens is the provider-reported output tokens (0 if unavailable).
	CompletionTokens int
	// CachedTokens is the provider-reported cached input tokens (0 if unavailable).
	CachedTokens int
	// ToolCalls is the number of tool calls dispatched in this turn.
	ToolCalls int
}

// --- Marker method implementations ---

// Event marks AgentTurnStart as a kit agent event.
func (AgentTurnStart) Event() {}

// Event marks AgentToken as a kit agent event.
func (AgentToken) Event() {}

// Event marks AgentThought as a kit agent event.
func (AgentThought) Event() {}

// Event marks AgentDone as a kit agent event.
func (AgentDone) Event() {}

// Event marks AgentError as a kit agent event.
func (AgentError) Event() {}

// Event marks AgentToolCall as a kit agent event.
func (AgentToolCall) Event() {}

// Event marks AgentToolResult as a kit agent event.
func (AgentToolResult) Event() {}

// Event marks AgentWaiting as a kit agent event.
func (AgentWaiting) Event() {}

// Event marks AgentMaxTurns as a kit agent event.
func (AgentMaxTurns) Event() {}

// Event marks AgentTurnUsage as a kit agent event.
func (AgentTurnUsage) Event() {}
