// Package agent implements a generic, embeddable LLM agent loop.
package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/latebit-io/nib/agent/event"
	"github.com/latebit-io/nib/ai/llm"
)

// Options holds the construction-time inputs for [New].
type Options struct {
	// Provider is the LLM provider used for every turn. Required.
	Provider llm.Provider

	// Events receives lifecycle events; nil discards them.
	Events chan<- event.Event

	// SystemPrompt is the system message prepended to run transcripts.
	SystemPrompt string

	// Tools are the tool implementations registered with this agent.
	Tools []Tool

	// MaxTurns caps LLM turns taken without an intervening reply.
	MaxTurns int

	// OneShot ends the run once no work is queued.
	OneShot bool

	// ParallelTools reports, by name, which tools may run together.
	ParallelTools func(name string) bool

	// Hooks are the application-layer extension points.
	Hooks Hooks
}

// Agent runs the multi-turn LLM loop on one goroutine.
type Agent struct {
	provider     llm.Provider
	events       chan<- event.Event
	systemPrompt string
	tools        map[string]Tool
	toolDefs     []llm.ToolDef
	// parallel holds the tools [Options.ParallelTools] admitted at construction.
	parallel map[string]bool
	hooks    Hooks
	maxTurns int
	oneShot  bool
	// closing, closed by [Agent.Close], releases a run delivering AgentEnd.
	closing chan struct{}

	// mu guards the fields below, never across provider/hook/tool calls.
	mu        sync.Mutex
	running   bool
	streaming bool
	cancel    context.CancelCauseFunc
	// doneCh closes after the latest run's AgentEnd; initially closed.
	doneCh           chan struct{}
	inputCh          chan llm.Message
	messages         []llm.Message
	pendingToolCalls map[string]bool
	lastErr          error
	closed           bool
}

// runResult is what a finished run hands back to [Agent.Run].
type runResult struct {
	end event.AgentEnd
	err error
}

// ErrInvalidOptions is what [New] returns for unusable Options.
var ErrInvalidOptions = errors.New("agent: invalid options")

// ErrRunInProgress is returned by [Agent.Prompt] during an active run.
var ErrRunInProgress = errors.New("agent: a run is already in progress")

// ErrClosed refuses a run started after [Agent.Close].
var ErrClosed = errors.New("agent: agent is closed")

// ErrAborted is the error of a run [Agent.Abort] stopped.
var ErrAborted = fmt.Errorf("agent: run aborted: %w", context.Canceled)

// errClosedMidRun is the cause [Agent.Close] aborts a run with.
var errClosedMidRun = fmt.Errorf("%w: %w", ErrClosed, context.Canceled)

// New validates opts and constructs an Agent.
func New(opts Options) (*Agent, error) {
	if opts.Provider == nil {
		return nil, fmt.Errorf("%w: Provider is required", ErrInvalidOptions)
	}
	if opts.MaxTurns < 0 {
		return nil, fmt.Errorf("%w: MaxTurns is negative (%d)", ErrInvalidOptions, opts.MaxTurns)
	}

	tools := make(map[string]Tool, len(opts.Tools))
	defs := make([]llm.ToolDef, 0, len(opts.Tools))
	parallel := make(map[string]bool)
	for i, t := range opts.Tools {
		if t == nil {
			return nil, fmt.Errorf("%w: Tools[%d] is nil", ErrInvalidOptions, i)
		}
		def := t.Definition()
		name := def.Function.Name
		if name == "" {
			return nil, fmt.Errorf("%w: Tools[%d] has empty Definition().Function.Name", ErrInvalidOptions, i)
		}
		if _, dup := tools[name]; dup {
			return nil, fmt.Errorf("%w: duplicate tool name %q", ErrInvalidOptions, name)
		}
		tools[name] = t
		defs = append(defs, def)
		if opts.ParallelTools != nil && opts.ParallelTools(name) {
			parallel[name] = true
		}
	}

	idle := make(chan struct{})
	close(idle)
	return &Agent{
		doneCh:       idle,
		provider:     opts.Provider,
		events:       opts.Events,
		systemPrompt: opts.SystemPrompt,
		tools:        tools,
		toolDefs:     defs,
		parallel:     parallel,
		hooks:        opts.Hooks,
		maxTurns:     opts.MaxTurns,
		oneShot:      opts.OneShot,
		closing:      make(chan struct{}),
	}, nil
}

// Prompt starts a new run from a user message.
func (a *Agent) Prompt(ctx context.Context, content string) error {
	msgs := make([]llm.Message, 0, 2)
	if a.systemPrompt != "" {
		msgs = append(msgs, llm.Message{Role: "system", Content: a.systemPrompt})
	}
	msgs = append(msgs, llm.Message{Role: "user", Content: content})
	return a.startRun(ctx, msgs, a.oneShot, nil)
}

// PromptWithMessages starts a new run from a caller-supplied transcript.
func (a *Agent) PromptWithMessages(ctx context.Context, messages []llm.Message) error {
	if len(messages) == 0 {
		return fmt.Errorf("%w: messages is empty", ErrInvalidOptions)
	}
	return a.startRun(ctx, slices.Clone(messages), a.oneShot, nil)
}

// Run starts a one-shot run, blocking until it ends.
func (a *Agent) Run(ctx context.Context, messages []llm.Message) (event.AgentEnd, error) {
	if len(messages) == 0 {
		return event.AgentEnd{}, fmt.Errorf("%w: messages is empty", ErrInvalidOptions)
	}
	result := make(chan runResult, 1)
	if err := a.startRun(ctx, slices.Clone(messages), true, result); err != nil {
		return event.AgentEnd{}, err
	}
	res := <-result
	return res.end, res.err
}

// startRun launches a run; non-nil result receives its outcome.
func (a *Agent) startRun(ctx context.Context, msgs []llm.Message, oneShot bool, result chan<- runResult) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return ErrClosed
	}
	if a.running {
		a.mu.Unlock()
		return ErrRunInProgress
	}

	// AgentEnd reports the cancel cause of an aborted run.
	runCtx, cancel := context.WithCancelCause(ctx)
	previous, doneCh := a.doneCh, make(chan struct{})
	// A one-shot run has a nil inputCh; Reply refuses.
	var inputCh chan llm.Message
	if !oneShot {
		inputCh = make(chan llm.Message, 1)
	}

	a.running = true
	a.streaming = false
	a.cancel = cancel
	a.doneCh = doneCh
	a.inputCh = inputCh
	a.messages = msgs
	a.pendingToolCalls = nil
	a.lastErr = nil
	a.mu.Unlock()

	go a.runLoop(runCtx, oneShot, result, previous)
	return nil
}

// Reply queues a follow-up for the active run.
func (a *Agent) Reply(ctx context.Context, content string) bool {
	return a.ReplyMessage(ctx, llm.Message{Content: content})
}

// ReplyMessage is [Agent.Reply] with a whole message.
func (a *Agent) ReplyMessage(_ context.Context, msg llm.Message) bool {
	msg.Role = "user"
	// The agent keeps its own copy of Images.
	msg.Images = slices.Clone(msg.Images)
	a.mu.Lock()
	ch := a.inputCh
	running := a.running
	a.mu.Unlock()
	if !running || ch == nil {
		return false
	}
	select {
	case ch <- msg:
		return true
	default:
		return false
	}
}

// Abort cancels the current run, if any.
func (a *Agent) Abort() {
	a.mu.Lock()
	cancel := a.cancel
	a.mu.Unlock()
	if cancel != nil {
		cancel(ErrAborted)
	}
}

// Close aborts the active run and refuses new ones.
func (a *Agent) Close() {
	a.mu.Lock()
	if !a.closed {
		a.closed = true
		close(a.closing)
	}
	cancel := a.cancel
	a.mu.Unlock()
	if cancel != nil {
		cancel(errClosedMidRun)
	}
}

// ReplaceMessages overwrites the saved transcript with msgs.
func (a *Agent) ReplaceMessages(msgs []llm.Message) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running {
		return ErrRunInProgress
	}
	if len(msgs) == 0 {
		a.messages = nil
		return nil
	}
	a.messages = slices.Clone(msgs)
	return nil
}

// State returns a snapshot of the agent's current state.
func (a *Agent) State() State {
	a.mu.Lock()
	defer a.mu.Unlock()

	var lastError string
	if a.lastErr != nil {
		lastError = a.lastErr.Error()
	}
	return State{
		Messages:         slices.Clone(a.messages),
		Streaming:        a.streaming,
		PendingToolCalls: maps.Clone(a.pendingToolCalls),
		LastError:        lastError,
	}
}

// WaitForIdle blocks until the latest run has fully unwound.
func (a *Agent) WaitForIdle() {
	a.mu.Lock()
	ch := a.doneCh
	a.mu.Unlock()
	<-ch
}
