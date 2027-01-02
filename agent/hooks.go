package agent

import (
	"context"

	"github.com/latebit-io/nib/agent/event"
	"github.com/latebit-io/nib/ai/llm"
)

// Hooks are the optional callbacks that extend the loop.
type Hooks struct {
	// BeforeToolCall fires before a tool call's Execute runs.
	BeforeToolCall func(ctx context.Context, c BeforeToolCallInput) (BeforeToolCallResult, error)

	// AfterToolCall fires as each Execute returns.
	AfterToolCall func(ctx context.Context, c AfterToolCallInput) (AfterToolCallResult, error)

	// TransformContext rewrites the message slice before each LLM call.
	TransformContext func(ctx context.Context, messages []llm.Message) ([]llm.Message, error)

	// SteeringMessages returns messages to inject after the current turn.
	SteeringMessages func(ctx context.Context) ([]llm.Message, error)

	// FollowUpMessages returns messages processed when the agent would stop.
	FollowUpMessages func(ctx context.Context) ([]llm.Message, error)

	// BeforePark returns the [event.AgentParked] payload before the loop parks.
	BeforePark func(ctx context.Context) (event.AgentParked, error)

	// OnTruncated fires when the provider's Done event reports Truncated=true.
	OnTruncated func(ctx context.Context, c TruncationInput) (TruncationResult, error)

	// OnMaxTurns fires when the turn cap ends the run.
	OnMaxTurns func(ctx context.Context) ([]llm.Message, error)
}

// BeforeToolCallInput describes the pending tool call to BeforeToolCall.
type BeforeToolCallInput struct {
	// CallID identifies the call within its turn; possibly empty.
	CallID string
	// Name is the tool name the LLM dispatched.
	Name string
	// Args is the raw JSON argument string from the LLM.
	Args string
}

// BeforeToolCallResult is what BeforeToolCall returns to block or override.
type BeforeToolCallResult struct {
	// Block prevents the tool from executing.
	Block bool
	// Reason is the message the LLM sees when blocked.
	Reason string
	// Args, when non-nil, replaces the arguments the model wrote.
	Args *string
}

// AfterToolCallInput describes a finished tool call to AfterToolCall.
type AfterToolCallInput struct {
	// CallID identifies the tool call that finished.
	CallID string
	// Name is the tool name that ran.
	Name string
	// Args is the raw JSON argument string from the LLM.
	Args string
	// Result is the tool's return value before hook overrides.
	Result ToolResult
}

// AfterToolCallResult is the optional override AfterToolCall returns.
type AfterToolCallResult struct {
	// Content overrides the tool result text (when non-nil).
	Content *string
	// IsError overrides the error flag (when non-nil).
	IsError *bool
	// Media, when non-nil, replaces the media the result carries.
	Media *Media
	// Terminate asks the agent to stop after this batch.
	Terminate bool
}

// TruncationInput describes a truncated turn to [Hooks.OnTruncated].
type TruncationInput struct {
	// Assistant is the truncated assistant message.
	Assistant llm.Message
	// ToolCalls is the truncated assistant message's pending tool calls.
	ToolCalls []llm.ToolCall
	// Consecutive counts the run's truncated responses in a row.
	Consecutive int
}

// TruncationResult is the decision [Hooks.OnTruncated] returns.
type TruncationResult struct {
	// Retry continues the loop with another turn.
	Retry bool
	// Messages are appended to the transcript before a retry.
	Messages []llm.Message
}
