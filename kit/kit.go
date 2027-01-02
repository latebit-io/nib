// Package kit is the surface for building nib agents.
package kit

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/latebit-io/nib/agent"
	agentevent "github.com/latebit-io/nib/agent/event"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit/event"
	"github.com/latebit-io/nib/kit/eventbus"
)

// Tool is the foundation's [agent.Tool] under kit.
type Tool = agent.Tool

// ToolResult is the foundation [agent.ToolResult] re-exported under kit.
type ToolResult = agent.ToolResult

// Media is the foundation [agent.Media] re-exported under kit.
type Media = agent.Media

// NewTool is [agent.NewTool]: a tool typed by struct A.
func NewTool[A any](name, description string, run func(ctx context.Context, args A) (string, error)) Tool {
	return agent.NewTool(name, description, run)
}

// NewResultTool is [agent.NewResultTool]: a typed tool returning whole results.
func NewResultTool[A any](name, description string, run func(ctx context.Context, args A) (ToolResult, error)) Tool {
	return agent.NewResultTool(name, description, run)
}

// Hooks is the foundation [agent.Hooks] re-exported under kit.
type Hooks = agent.Hooks

// BeforeToolCallInput is the foundation [agent.BeforeToolCallInput]
// re-exported under kit.
type BeforeToolCallInput = agent.BeforeToolCallInput

// BeforeToolCallResult is the foundation [agent.BeforeToolCallResult]
// re-exported under kit.
type BeforeToolCallResult = agent.BeforeToolCallResult

// AfterToolCallInput is the foundation [agent.AfterToolCallInput]
// re-exported under kit.
type AfterToolCallInput = agent.AfterToolCallInput

// AfterToolCallResult is the foundation [agent.AfterToolCallResult]
// re-exported under kit.
type AfterToolCallResult = agent.AfterToolCallResult

// TruncationInput is the foundation [agent.TruncationInput]
// re-exported under kit.
type TruncationInput = agent.TruncationInput

// TruncationResult is the foundation [agent.TruncationResult]
// re-exported under kit.
type TruncationResult = agent.TruncationResult

// State is the foundation [agent.State] re-exported under kit.
type State = agent.State

// RunResult is what [Agent.Run] returns.
type RunResult struct {
	// Done is the run's outcome, as published to subscribers.
	Done event.AgentDone
	// Messages is the full conversation transcript at run end.
	Messages []llm.Message
}

// ErrInvalidOptions is the foundation's [agent.ErrInvalidOptions] under kit.
var ErrInvalidOptions = agent.ErrInvalidOptions

// ErrRunInProgress wraps the foundation's [agent.ErrRunInProgress].
var ErrRunInProgress = agent.ErrRunInProgress

// ErrClosed is [agent.ErrClosed], returned after [Agent.Close].
var ErrClosed = agent.ErrClosed

// ErrInvalidPolicy is [Agent.Subscribe]'s error for an unknown [DropPolicy].
var ErrInvalidPolicy = eventbus.ErrInvalidPolicy

// ErrAborted is [agent.ErrAborted]: a cancelled run's [event.AgentDone.Err].
var ErrAborted = agent.ErrAborted

// ErrTruncated is [agent.ErrTruncated]: the error of a provider-truncated run.
var ErrTruncated = agent.ErrTruncated

// Config holds the construction-time inputs for [New].
type Config struct {
	// Provider is the LLM provider used for every turn. Required.
	Provider llm.Provider

	// SystemPrompt is the system message heading every run's transcript.
	SystemPrompt string

	// Toolset bundles the agent's tools, hooks and slash commands.
	Toolset Toolset

	// MaxTurns caps LLM turns between user messages.
	MaxTurns int

	// ParallelTools admits tools, by name, to run together.
	ParallelTools func(name string) bool
}

// Agent is the kit-level handle on a running agent.
type Agent struct {
	foundation       *agent.Agent
	foundationEvents chan agentevent.Event

	// bus fans every translated [event.Event] out to its [Subscription]s.
	bus *eventbus.Bus

	// done is closed by [Agent.Close]; the translator then exits.
	done chan struct{}

	// translatorDone closes when [Agent.translateEvents] returns; [Agent.Close] awaits it.
	translatorDone chan struct{}

	// closeOnce makes [Agent.Close] run once.
	closeOnce sync.Once
}

// New constructs an Agent from cfg.
func New(cfg Config) (*Agent, error) {
	if cfg.Provider == nil {
		return nil, fmt.Errorf("%w: Provider is required", ErrInvalidOptions)
	}

	tools, err := deduplicateTools(cfg.Toolset.Tools)
	if err != nil {
		return nil, err
	}

	foundationEvents := make(chan agentevent.Event, 64)

	f, err := agent.New(agent.Options{
		Provider:      cfg.Provider,
		Events:        foundationEvents,
		SystemPrompt:  cfg.SystemPrompt,
		Tools:         tools,
		Hooks:         cfg.Toolset.Hooks,
		MaxTurns:      cfg.MaxTurns,
		ParallelTools: cfg.ParallelTools,
	})
	if err != nil {
		return nil, err
	}

	a := &Agent{
		foundation:       f,
		foundationEvents: foundationEvents,
		bus:              eventbus.New(isStreamingEvent),
		done:             make(chan struct{}),
		translatorDone:   make(chan struct{}),
	}

	go a.translateEvents()
	return a, nil
}

// Subscribe registers a subscriber for events from now on.
func (a *Agent) Subscribe(opts SubscribeOptions) (*Subscription, error) {
	sub, err := a.bus.Subscribe(toEventBusOptions(opts))
	if errors.Is(err, eventbus.ErrClosed) {
		return nil, ErrClosed
	}
	if err != nil {
		return nil, err
	}
	return &Subscription{inner: sub}, nil
}

// Flush waits until subscribers hold every event sent before.
func (a *Agent) Flush(ctx context.Context) error {
	mark := flushMark{reached: make(chan struct{})}
	select {
	case a.foundationEvents <- mark:
	case <-a.translatorDone:
		return ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-mark.reached:
		return nil
	case <-a.translatorDone:
		return ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Prompt starts a new run with a user message.
func (a *Agent) Prompt(ctx context.Context, content string) error {
	return a.foundation.Prompt(ctx, content)
}

// PromptWithMessages starts a new run from a caller-supplied transcript.
func (a *Agent) PromptWithMessages(ctx context.Context, messages []llm.Message) error {
	return a.foundation.PromptWithMessages(ctx, messages)
}

// Run starts a one-shot run, blocking until it ends.
func (a *Agent) Run(ctx context.Context, messages []llm.Message) (RunResult, error) {
	end, err := a.foundation.Run(ctx, messages)
	return RunResult{Done: doneFrom(end), Messages: end.Messages}, err
}

// Reply queues a developer follow-up for the active run.
func (a *Agent) Reply(ctx context.Context, content string) bool {
	return a.foundation.Reply(ctx, content)
}

// ReplyMessage is [Agent.Reply] with a whole message.
func (a *Agent) ReplyMessage(ctx context.Context, msg llm.Message) bool {
	return a.foundation.ReplyMessage(ctx, msg)
}

// Cancel stops the current run, if any.
func (a *Agent) Cancel() {
	a.foundation.Abort()
}

// State returns a snapshot of the agent's current state.
func (a *Agent) State() State {
	return a.foundation.State()
}

// ReplaceMessages overwrites the saved transcript with msgs.
func (a *Agent) ReplaceMessages(msgs []llm.Message) error {
	return a.foundation.ReplaceMessages(msgs)
}

// WaitForIdle blocks until the latest run has fully unwound.
func (a *Agent) WaitForIdle() {
	a.foundation.WaitForIdle()
}

// Close aborts any run and closes every subscription.
func (a *Agent) Close() {
	a.closeOnce.Do(func() {
		// Refuses new runs and aborts the current one.
		a.foundation.Close()
		a.foundation.WaitForIdle()
		close(a.done)
		// Wait for translateEvents to drain remaining events and exit.
		<-a.translatorDone
		// Close the bus, which closes every subscription inbox.
		a.bus.Close()
	})
}
