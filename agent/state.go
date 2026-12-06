package agent

import "github.com/latebit-io/nib/ai/llm"

// State is a snapshot of an agent's runtime state.
type State struct {
	// Messages is the conversation transcript at snapshot time.
	Messages []llm.Message
	// Streaming is true while the agent is processing a turn.
	Streaming bool
	// PendingToolCalls is the set of tool call IDs currently executing.
	PendingToolCalls map[string]bool
	// LastError is the most recent loop-level error message.
	LastError string
}
