package contracttest

import (
	"context"
	"testing"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
)

// happyTool is a minimal tool satisfying the [kit.Tool] contract.
type happyTool struct{}

// Definition returns a stable, well-formed schema.
func (happyTool) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name:        "happy_test_tool",
			Description: "no-op tool for contracttest verification",
			Parameters: llm.FunctionParams{
				Type:       "object",
				Properties: map[string]llm.FunctionParam{},
				Required:   nil,
			},
		},
	}
}

// Execute returns an empty result for any input.
func (happyTool) Execute(_ context.Context, _ llm.ToolCall) kit.ToolResult {
	return kit.ToolResult{Content: "ok"}
}

// TestTool_HappyImplementationPasses confirms the fixture passes a
// canonical conforming tool.
func TestTool_HappyImplementationPasses(t *testing.T) {
	Tool(t, func() kit.Tool { return happyTool{} })
}

// TestTool_TypedToolPasses checks a [kit.NewTool] tool holds the contract.
func TestTool_TypedToolPasses(t *testing.T) {
	type args struct {
		Path string `json:"path"`
	}
	Tool(t, func() kit.Tool {
		return kit.NewTool("typed_test_tool", "typed tool for contracttest verification",
			func(context.Context, args) (string, error) { return "ok", nil })
	})
}
