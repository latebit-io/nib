package toolshell

import (
	"context"
	"strings"
	"testing"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/dyncontext"
	"github.com/latebit-io/nib/kit/tools/bash"
)

// shell is a bash tool that records the calls it gets.
type shell struct {
	calls  []llm.ToolCall
	result agent.ToolResult
}

func (s *shell) Definition() llm.ToolDef {
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: bash.Name}}
}

func (s *shell) Execute(_ context.Context, call llm.ToolCall) agent.ToolResult {
	s.calls = append(s.calls, call)
	return s.result
}

// directed is a tool with a shell of its own, as a skill has.
type directed struct{ runner dyncontext.Runner }

func (d directed) Definition() llm.ToolDef {
	return llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: "skill_x"}}
}

func (d directed) Execute(context.Context, llm.ToolCall) agent.ToolResult { return agent.ToolResult{} }

func (d directed) BindShell(r dyncontext.Runner) kit.Tool { d.runner = r; return d }

// bound returns the runner Bind gave the directed tool.
func bound(t *testing.T, tools []kit.Tool, hooks kit.Hooks) dyncontext.Runner {
	t.Helper()
	for _, tool := range Bind(tools, hooks) {
		if d, ok := tool.(directed); ok {
			return d.runner
		}
	}
	t.Fatal("no directed tool after Bind")
	return nil
}

// TestBind: a directive is a bash call the hooks see first and may
// refuse, and whose result they may change.
func TestBind(t *testing.T) {
	ctx := context.Background()
	sh := &shell{result: agent.ToolResult{Content: "hi\n"}}
	var seen []kit.BeforeToolCallInput
	hooks := kit.Hooks{
		BeforeToolCall: func(_ context.Context, c kit.BeforeToolCallInput) (kit.BeforeToolCallResult, error) {
			seen = append(seen, c)
			return kit.BeforeToolCallResult{Block: strings.Contains(c.Args, "rm")}, nil
		},
		AfterToolCall: func(_ context.Context, c kit.AfterToolCallInput) (kit.AfterToolCallResult, error) {
			out := strings.ToUpper(c.Result.Content)
			return kit.AfterToolCallResult{Content: &out}, nil
		},
	}
	r := bound(t, []kit.Tool{directed{}, sh}, hooks)

	if out, err := r.Run(ctx, "echo hi"); err != nil || out != "HI\n" {
		t.Errorf("Run(echo hi) = %q, %v; want the after hook's HI", out, err)
	}
	if len(seen) != 1 || seen[0].Name != bash.Name || seen[0].Args != `{"command":"echo hi"}` || len(sh.calls) != 1 || sh.calls[0].ID != seen[0].CallID {
		t.Errorf("hooks saw %+v, shell got %+v; want one bash call with the same ID", seen, sh.calls)
	}
	// Arguments a hook writes are the ones that run.
	prev := hooks.BeforeToolCall
	rewritten := `{"command":"echo safe"}`
	hooks.BeforeToolCall = func(ctx context.Context, c kit.BeforeToolCallInput) (kit.BeforeToolCallResult, error) {
		if strings.Contains(c.Args, "unsafe") {
			return kit.BeforeToolCallResult{Args: &rewritten}, nil
		}
		return prev(ctx, c)
	}
	r = bound(t, []kit.Tool{directed{}, sh}, hooks)
	if _, err := r.Run(ctx, "echo unsafe"); err != nil || sh.calls[len(sh.calls)-1].Function.Arguments != rewritten {
		t.Errorf("a rewritten command: err = %v, shell got %+v; want %s", err, sh.calls[len(sh.calls)-1], rewritten)
	}
	sh.calls = sh.calls[:1]
	if _, err := r.Run(ctx, "rm -rf x"); err == nil || len(sh.calls) != 1 {
		t.Errorf("a blocked command: err = %v, shell calls = %d; want an error and no call", err, len(sh.calls))
	}
	sh.result = agent.ToolResult{Content: "refused", IsError: true}
	if _, err := r.Run(ctx, "echo again"); err == nil || !strings.Contains(err.Error(), "REFUSED") {
		t.Errorf("a failed command: err = %v; want the result as an error", err)
	}
}

// TestBind_NoShell: without a bash tool every directive is refused.
func TestBind_NoShell(t *testing.T) {
	r := bound(t, []kit.Tool{directed{}}, kit.Hooks{})
	if _, err := r.Run(context.Background(), "echo hi"); err != errNoShell {
		t.Errorf("err = %v; want errNoShell", err)
	}
}
