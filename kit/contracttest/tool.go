package contracttest

import (
	"context"
	"sync"
	"testing"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
)

// Tool runs the [kit.Tool] contract suite against ctor's tools.
func Tool(t *testing.T, ctor func() kit.Tool) {
	t.Helper()
	if ctor == nil {
		t.Fatal("contracttest.Tool: ctor must be non-nil")
	}

	t.Run("DefinitionIsWellFormed", func(t *testing.T) {
		t.Parallel()
		tool := ctor()
		def := tool.Definition()
		if def.Type != "function" {
			t.Fatalf("contract: Definition().Type = %q, want %q", def.Type, "function")
		}
		if def.Function.Name == "" {
			t.Fatal("contract: Definition().Function.Name must be non-empty (LLM cannot dispatch a nameless tool)")
		}
		if def.Function.Parameters.Type == "" {
			t.Fatal("contract: Definition().Function.Parameters.Type must be set (typically \"object\")")
		}
	})

	t.Run("DefinitionIsStableAcrossCalls", func(t *testing.T) {
		t.Parallel()
		tool := ctor()
		d1 := tool.Definition()
		d2 := tool.Definition()
		if d1.Function.Name != d2.Function.Name {
			t.Fatalf("contract: Definition().Function.Name changed across calls (%q vs %q)", d1.Function.Name, d2.Function.Name)
		}
		if d1.Type != d2.Type {
			t.Fatalf("contract: Definition().Type changed across calls (%q vs %q)", d1.Type, d2.Type)
		}
	})

	t.Run("ExecuteHandlesMalformedArgs", func(t *testing.T) {
		t.Parallel()
		tool := ctor()
		// Malformed arguments must return a ToolResult, not panic.
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("contract: Execute panicked on malformed args: %v", r)
			}
		}()
		res := tool.Execute(context.Background(), llm.ToolCall{
			ID:   "contracttest-malformed",
			Type: "function",
			Function: llm.FunctionCall{
				Name:      tool.Definition().Function.Name,
				Arguments: "{not valid json",
			},
		})
		// The result is not checked: only a panic fails.
		_ = res
	})

	t.Run("ExecuteHandlesEmptyArgs", func(t *testing.T) {
		t.Parallel()
		tool := ctor()
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("contract: Execute panicked on empty args object: %v", r)
			}
		}()
		// Result ignored: only a panic fails this subtest.
		_ = tool.Execute(context.Background(), llm.ToolCall{
			ID:   "contracttest-empty",
			Type: "function",
			Function: llm.FunctionCall{
				Name:      tool.Definition().Function.Name,
				Arguments: "{}",
			},
		})
	})

	t.Run("ConcurrentExecuteSafe", func(t *testing.T) {
		t.Parallel()
		tool := ctor()
		const n = 8
		var wg sync.WaitGroup
		wg.Add(n)
		for i := range n {
			go func(i int) {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("contract: concurrent Execute panicked (goroutine %d): %v", i, r)
					}
				}()
				// Result ignored: only a concurrent panic fails this subtest.
				_ = tool.Execute(context.Background(), llm.ToolCall{
					ID:   "contracttest-concurrent",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      tool.Definition().Function.Name,
						Arguments: "{}",
					},
				})
			}(i)
		}
		wg.Wait()
	})
}
