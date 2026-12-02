// Package toolshell runs a tool's own shell commands (a skill's directives)
// as calls to the agent's bash tool, so the permission gate, plugin hooks
// and the shell's refusals apply to them as to the model's commands.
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

// errNoShell refuses a directive in an agent without a bash tool.
var errNoShell = errors.New("this agent has no shell")

// seq numbers the calls a runner makes. It is shared by every runner, so
// a session's agents never give one gate the same call ID twice.
var seq atomic.Uint64

// Bind returns tools with every [kit.ShellBinder] bound to a runner over
// the bash tool among them and hooks. Without a bash tool, every command
// is refused.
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

// runner sends each command to bash as a tool call, between the hooks.
type runner struct {
	bash  kit.Tool
	hooks kit.Hooks
}

// Run implements [dyncontext.Runner]. A refusal or a failed command is an
// error, so it is not inlined as if it were the command's output.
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
		// A hook may write the arguments, as for a call the model makes.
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
