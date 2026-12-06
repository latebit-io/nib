package agent

import (
	"context"

	"github.com/latebit-io/nib/ai/llm"
)

// Tool is a capability the agent can invoke.
type Tool interface {
	// Definition returns the tool's function schema for the LLM.
	Definition() llm.ToolDef

	// Execute handles a tool call and returns its result.
	Execute(ctx context.Context, call llm.ToolCall) ToolResult
}

// ToolResult is what a tool returns to the loop.
type ToolResult struct {
	// Content is the text returned to the LLM.
	Content string

	// IsError flags that the tool execution failed.
	IsError bool

	// Media holds what the model looks at, or nil.
	Media *Media
}

// Media is what a tool shows the model.
type Media struct {
	// Images are pictures, sent to the model with the result.
	Images []llm.Image
}

// images returns the result's pictures, if any.
func (r ToolResult) images() []llm.Image {
	if r.Media == nil {
		return nil
	}
	return r.Media.Images
}

// toolError wraps err as the model's error result.
func toolError(err error) ToolResult {
	return ToolResult{Content: "Error: " + err.Error(), IsError: true}
}
