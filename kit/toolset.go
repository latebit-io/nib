package kit

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/latebit-io/nib/agent/event"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit/command"
)

// Toolset bundles tools, hooks and slash commands.
type Toolset struct {
	// Tools are the tool implementations in this bundle.
	Tools []Tool

	// Hooks are the lifecycle hooks this bundle contributes.
	Hooks Hooks

	// Commands are this bundle's slash commands, in order.
	Commands []command.Command
}

// Merge combines toolsets into a single Toolset.
func Merge(sets ...Toolset) Toolset {
	var (
		tools    []Tool
		commands []command.Command
	)
	for _, s := range sets {
		tools = append(tools, s.Tools...)
		commands = append(commands, s.Commands...)
	}

	return Toolset{
		Tools:    tools,
		Hooks:    mergeHooks(sets),
		Commands: commands,
	}
}

// mergeHooks chains every non-nil hook across all toolsets.
func mergeHooks(sets []Toolset) Hooks {
	var (
		befores     []func(context.Context, BeforeToolCallInput) (BeforeToolCallResult, error)
		afters      []func(context.Context, AfterToolCallInput) (AfterToolCallResult, error)
		transforms  []func(context.Context, []llm.Message) ([]llm.Message, error)
		steerings   []func(context.Context) ([]llm.Message, error)
		followUps   []func(context.Context) ([]llm.Message, error)
		beforeParks []func(context.Context) (event.AgentParked, error)
		truncs      []func(context.Context, TruncationInput) (TruncationResult, error)
		onMaxTurns  []func(context.Context) ([]llm.Message, error)
	)
	for _, s := range sets {
		if s.Hooks.BeforeToolCall != nil {
			befores = append(befores, s.Hooks.BeforeToolCall)
		}
		if s.Hooks.AfterToolCall != nil {
			afters = append(afters, s.Hooks.AfterToolCall)
		}
		if s.Hooks.TransformContext != nil {
			transforms = append(transforms, s.Hooks.TransformContext)
		}
		if s.Hooks.SteeringMessages != nil {
			steerings = append(steerings, s.Hooks.SteeringMessages)
		}
		if s.Hooks.FollowUpMessages != nil {
			followUps = append(followUps, s.Hooks.FollowUpMessages)
		}
		if s.Hooks.BeforePark != nil {
			beforeParks = append(beforeParks, s.Hooks.BeforePark)
		}
		if s.Hooks.OnTruncated != nil {
			truncs = append(truncs, s.Hooks.OnTruncated)
		}
		if s.Hooks.OnMaxTurns != nil {
			onMaxTurns = append(onMaxTurns, s.Hooks.OnMaxTurns)
		}
	}

	return Hooks{
		BeforeToolCall:   chainBeforeToolCall(befores),
		AfterToolCall:    chainAfterToolCall(afters),
		TransformContext: chainTransformContext(transforms),
		SteeringMessages: chainGetMessages(steerings),
		FollowUpMessages: chainGetMessages(followUps),
		BeforePark:       chainBeforePark(beforeParks),
		OnTruncated:      chainOnTruncated(truncs),
		OnMaxTurns:       chainGetMessages(onMaxTurns),
	}
}

// chainBeforePark chains BeforePark hooks in order, OR-ing Finished.
func chainBeforePark(fns []func(context.Context) (event.AgentParked, error)) func(context.Context) (event.AgentParked, error) {
	switch len(fns) {
	case 0:
		return nil
	case 1:
		return fns[0]
	}
	return func(ctx context.Context) (event.AgentParked, error) {
		var merged event.AgentParked
		for _, fn := range fns {
			res, err := fn(ctx)
			if res.Finished {
				merged.Finished = true
			}
			if err != nil {
				return merged, err
			}
		}
		return merged, nil
	}
}

// chainBeforeToolCall chains before-tool-call hooks; the first Block short-circuits.
func chainBeforeToolCall(fns []func(context.Context, BeforeToolCallInput) (BeforeToolCallResult, error)) func(context.Context, BeforeToolCallInput) (BeforeToolCallResult, error) {
	switch len(fns) {
	case 0:
		return nil
	case 1:
		return fns[0]
	}
	return func(ctx context.Context, c BeforeToolCallInput) (BeforeToolCallResult, error) {
		var args *string
		for _, fn := range fns {
			res, err := fn(ctx, c)
			if err != nil {
				return res, err
			}
			if res.Block {
				return res, nil
			}
			if res.Args != nil {
				args, c.Args = res.Args, *res.Args
			}
		}
		return BeforeToolCallResult{Args: args}, nil
	}
}

// chainAfterToolCall chains after-tool-call hooks, each seeing the prior result.
func chainAfterToolCall(fns []func(context.Context, AfterToolCallInput) (AfterToolCallResult, error)) func(context.Context, AfterToolCallInput) (AfterToolCallResult, error) {
	switch len(fns) {
	case 0:
		return nil
	case 1:
		return fns[0]
	}
	return func(ctx context.Context, c AfterToolCallInput) (AfterToolCallResult, error) {
		var merged AfterToolCallResult
		for _, fn := range fns {
			res, err := fn(ctx, c)
			if res.Content != nil {
				merged.Content = res.Content
				c.Result.Content = *res.Content
			}
			if res.IsError != nil {
				merged.IsError = res.IsError
				c.Result.IsError = *res.IsError
			}
			if res.Media != nil {
				merged.Media = res.Media
				c.Result.Media = res.Media
			}
			if res.Terminate {
				merged.Terminate = true
			}
			if err != nil {
				return merged, err
			}
		}
		return merged, nil
	}
}

// chainTransformContext pipelines transform hooks, each receiving the prior output.
func chainTransformContext(fns []func(context.Context, []llm.Message) ([]llm.Message, error)) func(context.Context, []llm.Message) ([]llm.Message, error) {
	switch len(fns) {
	case 0:
		return nil
	case 1:
		return fns[0]
	}
	return func(ctx context.Context, msgs []llm.Message) ([]llm.Message, error) {
		for _, fn := range fns {
			out, err := fn(ctx, msgs)
			if err != nil {
				return nil, err
			}
			if out != nil {
				msgs = out
			}
		}
		return msgs, nil
	}
}

// chainGetMessages concatenates message slices from all hooks.
func chainGetMessages(fns []func(context.Context) ([]llm.Message, error)) func(context.Context) ([]llm.Message, error) {
	switch len(fns) {
	case 0:
		return nil
	case 1:
		return fns[0]
	}
	return func(ctx context.Context) ([]llm.Message, error) {
		var all []llm.Message
		for _, fn := range fns {
			msgs, err := fn(ctx)
			if err != nil {
				return nil, err
			}
			all = append(all, msgs...)
		}
		return all, nil
	}
}

// chainOnTruncated chains truncation hooks; the last non-zero result wins.
func chainOnTruncated(fns []func(context.Context, TruncationInput) (TruncationResult, error)) func(context.Context, TruncationInput) (TruncationResult, error) {
	switch len(fns) {
	case 0:
		return nil
	case 1:
		return fns[0]
	}
	return func(ctx context.Context, c TruncationInput) (TruncationResult, error) {
		var last TruncationResult
		for _, fn := range fns {
			res, err := fn(ctx, c)
			if res.Retry || len(res.Messages) > 0 {
				last = res
			}
			if err != nil {
				return last, err
			}
		}
		return last, nil
	}
}

// deduplicateTools keeps each name's first tool and rejects nil.
func deduplicateTools(tools []Tool) ([]Tool, error) {
	seen := make(map[string]bool, len(tools))
	deduped := make([]Tool, 0, len(tools))
	for i, t := range tools {
		if t == nil {
			return nil, fmt.Errorf("%w: nil tool at index %d", ErrInvalidOptions, i)
		}
		name := strings.ToLower(t.Definition().Function.Name)
		if seen[name] {
			slog.Warn("kit: duplicate tool dropped", "name", name)
			continue
		}
		seen[name] = true
		deduped = append(deduped, t)
	}
	return deduped, nil
}
