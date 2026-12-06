// Package event defines the generic agent-loop lifecycle events.
package event

import "github.com/latebit-io/nib/ai/llm"

// Event is the sealed interface of every loop event.
type Event interface {
	agentEvent()
}

// AgentStart marks the beginning of a run.
type AgentStart struct{}

// AgentEnd marks the end of a run, exactly once.
type AgentEnd struct {
	// Messages is the full conversation transcript at run-end.
	Messages []llm.Message
	// Reason says why the run ended.
	Reason EndReason
	// Usage totals the run's turns.
	Usage RunUsage
	// FinalText is the model's last non-empty text this run.
	FinalText string
	// Err is the run's reported error or abort cause.
	Err error
}

// EndReason says why a run ended; see [AgentEnd.Reason].
type EndReason string

const (
	// EndCompleted means a one-shot run finished with nothing left.
	EndCompleted EndReason = "completed"
	// EndAborted means the run's context was cancelled.
	EndAborted EndReason = "aborted"
	// EndError means the run failed; [Error] carries the cause.
	EndError EndReason = "error"
	// EndMaxTurns means the turn cap was reached; [MaxTurnsReached] precedes.
	EndMaxTurns EndReason = "max_turns"
	// EndTerminated means a whole tool batch asked to stop.
	EndTerminated EndReason = "terminated"
	// EndTruncated means the output budget ran out, without retry.
	EndTruncated EndReason = "truncated"
)

// RunUsage totals the provider-reported usage of a run's turns.
type RunUsage struct {
	// Turns is the number of LLM turns that completed.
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

// TurnStart marks the start of a single turn.
type TurnStart struct{}

// TurnEnd marks the end of a single turn.
type TurnEnd struct {
	// Message is the finalized assistant message for this turn.
	Message llm.Message
}

// MessageStart signals the start of streaming an assistant message.
type MessageStart struct{}

// MessageUpdate carries one streamed delta from the LLM.
type MessageUpdate struct {
	// Delta is the text fragment appended to the message.
	Delta string
}

// ThinkingUpdate carries a delta of the model's reasoning.
type ThinkingUpdate struct {
	// Delta is the reasoning text newly streamed.
	Delta string
}

// MessageEnd signals the assistant message has finished streaming.
type MessageEnd struct {
	// Message is the finalized assistant message.
	Message llm.Message
}

// ToolStart announces a tool call about to execute.
type ToolStart struct {
	// CallID uniquely identifies this tool call within the conversation.
	CallID string
	// Name is the tool name (e.g., "read_file").
	Name string
	// Args is the raw JSON argument string from the LLM.
	Args string
}

// ToolEnd reports a tool call has completed.
type ToolEnd struct {
	// CallID identifies the tool call that ended.
	CallID string
	// Name is the tool name, as in the call's [ToolStart].
	Name string
	// Args are the call's arguments at its end.
	Args string
	// Result is the text fed back to the LLM.
	Result string
	// IsError is true when the tool execution failed.
	IsError bool
}

// TurnUsage reports the provider's token usage for one turn.
type TurnUsage struct {
	// Turn is the 1-indexed turn number within the current run.
	Turn int
	// PromptTokens is the provider-reported fresh (uncached) input tokens.
	PromptTokens int
	// CompletionTokens is the provider-reported output tokens (0 if unavailable).
	CompletionTokens int
	// CachedTokens is the provider-reported cached input tokens (0 if unavailable).
	CachedTokens int
	// ToolCalls counts the tool calls dispatched in this turn.
	ToolCalls int
}

// Error carries a loop-level error that ends the run.
type Error struct {
	// Err is the human-readable error message.
	Err string
}

// MaxTurnsReached signals the turn cap stopped the run.
type MaxTurnsReached struct {
	// Turns counts LLM turns since the last user input.
	Turns int
}

// AgentParked signals the loop is parking for a reply.
type AgentParked struct {
	// Finished is the application's "all work done" signal.
	Finished bool
}

// agentEvent satisfies [Event].
func (AgentStart) agentEvent() {}

// agentEvent satisfies [Event].
func (AgentEnd) agentEvent() {}

// agentEvent satisfies [Event].
func (TurnStart) agentEvent() {}

// agentEvent satisfies [Event].
func (TurnEnd) agentEvent() {}

// agentEvent satisfies [Event].
func (MessageStart) agentEvent() {}

// agentEvent satisfies [Event].
func (MessageUpdate) agentEvent() {}

// agentEvent satisfies [Event].
func (ThinkingUpdate) agentEvent() {}

// agentEvent satisfies [Event].
func (MessageEnd) agentEvent() {}

// agentEvent satisfies [Event].
func (ToolStart) agentEvent() {}

// agentEvent satisfies [Event].
func (ToolEnd) agentEvent() {}

// agentEvent satisfies [Event].
func (TurnUsage) agentEvent() {}

// agentEvent satisfies [Event].
func (Error) agentEvent() {}

// agentEvent satisfies [Event].
func (MaxTurnsReached) agentEvent() {}

// agentEvent satisfies [Event].
func (AgentParked) agentEvent() {}
