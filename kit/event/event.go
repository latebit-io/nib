// Package event defines the events agents send to frontends.
package event

// Event marks types sent on an agent's event channel.
type Event interface {
	// Event marks the type as a kit agent event. No-op.
	Event()
}

// --- Streaming + lifecycle events ---

// AgentTurnStart signals the agent is starting a model turn.
type AgentTurnStart struct{}

// AgentToken delivers streaming text from the LLM.
type AgentToken struct {
	// Text is the text delta from the LLM stream.
	Text string
}

// AgentThought delivers the model's reasoning as it streams.
type AgentThought struct {
	// Text is the reasoning text delta.
	Text string
}

// AgentDone signals the agent loop has finished.
type AgentDone struct {
	// Success is true for a completed or policy-stopped run.
	Success bool
	// Reason says why the loop ended.
	Reason EndReason
	// Usage totals the run's turns.
	Usage RunUsage
	// FinalText is the last non-empty text the model wrote.
	FinalText string
	// Err is the run's error, or its cancellation cause.
	Err error
}

// EndReason says why a run ended; see [AgentDone.Reason].
type EndReason string

const (
	// EndCompleted: a one-shot run finished with nothing left.
	EndCompleted EndReason = "completed"
	// EndAborted: Cancel or the caller's context cancelled the run.
	EndAborted EndReason = "aborted"
	// EndError: the run failed; an [AgentError] carries the cause.
	EndError EndReason = "error"
	// EndMaxTurns: the turn cap was reached; [AgentMaxTurns] precedes.
	EndMaxTurns EndReason = "max_turns"
	// EndTerminated: a batch's tool results all asked to stop.
	EndTerminated EndReason = "terminated"
	// EndTruncated: the output budget ran out with no retry.
	EndTruncated EndReason = "truncated"
)

// RunUsage totals the provider-reported usage of a run's turns.
type RunUsage struct {
	// Turns counts LLM turns that ran to their end.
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
type AgentToolCall struct {
	// Name is the tool name (e.g., "search_project", "read_file").
	Name string
	// Args is the raw JSON arguments for the tool call.
	Args string
	// CallID identifies the call; its [AgentToolResult] carries the same.
	CallID string
}

// AgentToolResult signals a tool call finished.
type AgentToolResult struct {
	// CallID is the [AgentToolCall.CallID] of the call that finished.
	CallID string
	// Name is the tool name, as in the call's [AgentToolCall].
	Name string
	// Args are the call's arguments at its end.
	Args string
	// IsError is true when the tool reported a failure.
	IsError bool
	// Output is the result text the model is given.
	Output string
}

// AgentWaiting signals the agent is waiting for user input.
type AgentWaiting struct {
	// Finished: a BeforePark hook said the work is done.
	Finished bool
}

// AgentMaxTurns signals the run stopped at the turn cap.
type AgentMaxTurns struct {
	// Turns counts LLM turns since the last user input.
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
	// ToolCalls counts the tool calls dispatched in this turn.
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
