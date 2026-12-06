// Package toolshell runs tools' shell commands as bash-tool calls.
package toolshell

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/tools/bash"
)

// errNoShell refuses a directive when the agent lacks bash.
var errNoShell = errors.New("this agent has no shell")

// seq numbers calls across every runner.
var seq atomic.Uint64

// Bind returns tools with each [kit.ShellBinder] bound to bash.
func Bind(tools []kit.Tool, hooks kit.Hooks) []kit.Tool {
	i := slices.IndexFunc(tools, func(t kit.Tool) bool { return t.Definition().Function.Name == bash.Name })
	r := &runner{hooks: hooks}
	if i >= 0 {
		r.bash = tools[i]
	}
	out := make([]kit.Tool, len(tools))
	for i, t := range tools {
		out[i] = kit.BindToolShell(t, r)
	}
	return out
}

// runner runs commands as bash tool calls between hooks.
type runner struct {
	bash  kit.Tool
	hooks kit.Hooks
}

// Run implements [dyncontext.Runner]; refusals and failed commands are errors.
func (r *runner) Run(ctx context.Context, command string) (string, error) {
	if r.bash == nil {
		return "", errNoShell
	}
	call := llm.ToolCall{
		ID:       fmt.Sprintf("directive-%d", seq.Add(1)),
		Type:     "function",
		Function: llm.FunctionCall{Name: bash.Name, Arguments: bash.ArgsOf(command)},
	}
	if before := r.hooks.BeforeToolCall; before != nil {
		res, err := before(ctx, kit.BeforeToolCallInput{CallID: call.ID, Name: bash.Name, Args: call.Function.Arguments})
		if err != nil {
			return "", err
		}
		if res.Block {
			return "", errors.New(cmp.Or(res.Reason, "the command was blocked"))
		}
		// A hook may rewrite the arguments.
		if res.Args != nil {
			call.Function.Arguments = *res.Args
		}
	}
	result := r.bash.Execute(ctx, call)
	if after := r.hooks.AfterToolCall; after != nil {
		res, err := after(ctx, kit.AfterToolCallInput{CallID: call.ID, Name: bash.Name, Args: call.Function.Arguments, Result: result})
		if err != nil {
			return "", err
		}
		if res.Content != nil {
			result.Content = *res.Content
		}
		if res.IsError != nil {
			result.IsError = *res.IsError
		}
	}
	if result.IsError {
		return "", errors.New(result.Content)
	}
	return result.Content, nil
}
