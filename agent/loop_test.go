package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/latebit-io/nib/agent/event"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmtest"
)

// recordingTool records every call and returns a configurable result.
type recordingTool struct {
	def    llm.ToolDef
	result ToolResult

	mu    sync.Mutex
	calls []llm.ToolCall
}

func (t *recordingTool) Definition() llm.ToolDef { return t.def }
func (t *recordingTool) Execute(_ context.Context, c llm.ToolCall) ToolResult {
	t.mu.Lock()
	t.calls = append(t.calls, c)
	t.mu.Unlock()
	return t.result
}
func (t *recordingTool) Calls() []llm.ToolCall {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]llm.ToolCall, len(t.calls))
	copy(out, t.calls)
	return out
}

// drainEvents reads up to want events, within 2s.
func drainEvents(ch <-chan event.Event, want int) []event.Event {
	out := make([]event.Event, 0, want)
	deadline := time.After(2 * time.Second)
	for len(out) < want {
		select {
		case ev := <-ch:
			out = append(out, ev)
		case <-deadline:
			return out
		}
	}
	return out
}

// drainUntilEnd reads events until [event.AgentEnd] or a 2s deadline.
func drainUntilEnd(ch <-chan event.Event) []event.Event {
	out := make([]event.Event, 0, 16)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ch:
			out = append(out, ev)
			if _, ok := ev.(event.AgentEnd); ok {
				return out
			}
		case <-deadline:
			return out
		}
	}
}

// findEvent returns the first T event in evs.
func findEvent[T event.Event](evs []event.Event) (T, bool) {
	var zero T
	for _, ev := range evs {
		if t, ok := ev.(T); ok {
			return t, true
		}
	}
	return zero, false
}

// countEvents counts the events of type T in evs.
func countEvents[T event.Event](evs []event.Event) int {
	var n int
	for _, ev := range evs {
		if _, ok := ev.(T); ok {
			n++
		}
	}
	return n
}

// TestPrompt_TerminatesOnNoToolCalls checks a single turn with no tool calls.
func TestPrompt_TerminatesOnNoToolCalls(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.TextUsage(&llm.Usage{
		PromptTokens:     10,
		CompletionTokens: 2,
	}, "Hello", " world"))
	events := make(chan event.Event, 32)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := a.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	// Collect events until the turn's TurnEnd.
	collected := make([]event.Event, 0, 8)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			collected = append(collected, ev)
			if _, ok := ev.(event.TurnEnd); ok {
				goto Parked
			}
		case <-deadline:
			t.Fatalf("timed out before TurnEnd: got %d events", len(collected))
		}
	}
Parked:

	// Parked: not streaming, transcript holds user and assistant.
	state := a.State()
	if state.Streaming {
		t.Errorf("State.Streaming = true; want false after MessageEnd")
	}
	if got := len(state.Messages); got != 2 {
		t.Errorf("State.Messages length = %d; want 2 (user, assistant)", got)
	}

	a.Abort()
	a.WaitForIdle()

	// Drain any trailing events (should include AgentEnd).
	rest := drainEvents(events, 4)
	all := append(collected, rest...)

	if _, ok := findEvent[event.AgentStart](all); !ok {
		t.Errorf("missing AgentStart")
	}
	if _, ok := findEvent[event.MessageStart](all); !ok {
		t.Errorf("missing MessageStart")
	}
	updates := countEvents[event.MessageUpdate](all)
	if updates != 2 {
		t.Errorf("MessageUpdate count = %d; want 2", updates)
	}
	end, ok := findEvent[event.MessageEnd](all)
	if !ok {
		t.Fatalf("missing MessageEnd")
	}
	if end.Message.Content != "Hello world" {
		t.Errorf("MessageEnd.Content = %q; want %q", end.Message.Content, "Hello world")
	}
	usage, ok := findEvent[event.TurnUsage](all)
	if !ok {
		t.Fatalf("missing TurnUsage")
	}
	if usage.PromptTokens != 10 || usage.CompletionTokens != 2 {
		t.Errorf("TurnUsage = %+v; want PromptTokens=10 CompletionTokens=2", usage)
	}
	if _, ok := findEvent[event.AgentEnd](all); !ok {
		t.Errorf("missing AgentEnd")
	}
}

// TestPrompt_CarriesReasoningTrace checks Done's Reasoning reaches the message and transcript.
func TestPrompt_CarriesReasoningTrace(t *testing.T) {
	t.Parallel()

	trace := &llm.ReasoningTrace{Blocks: []llm.ReasoningBlock{
		{Type: "thinking", Text: "let me think", Signature: "sig-abc"},
	}}
	provider := llmtest.NewScripted([]llm.StreamEvent{
		{Token: "answer"},
		{Done: true, Reasoning: trace, Usage: &llm.Usage{PromptTokens: 5, CompletionTokens: 1}},
	})
	events := make(chan event.Event, 32)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	collected := make([]event.Event, 0, 8)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			collected = append(collected, ev)
			if _, ok := ev.(event.TurnEnd); ok {
				goto Parked
			}
		case <-deadline:
			t.Fatalf("timed out before TurnEnd")
		}
	}
Parked:
	a.Abort()
	a.WaitForIdle()
	all := append(collected, drainEvents(events, 4)...)

	end, ok := findEvent[event.MessageEnd](all)
	if !ok {
		t.Fatal("missing MessageEnd")
	}
	if end.Message.Reasoning != trace {
		t.Errorf("MessageEnd.Message.Reasoning = %v; want the verbatim trace pointer", end.Message.Reasoning)
	}

	// The persisted assistant turn carries the trace.
	msgs := a.State().Messages
	last := msgs[len(msgs)-1]
	if last.Role != "assistant" || last.Reasoning == nil || len(last.Reasoning.Blocks) != 1 {
		t.Fatalf("persisted assistant message missing reasoning: %+v", last)
	}
	if last.Reasoning.Blocks[0].Signature != "sig-abc" {
		t.Errorf("reasoning signature not preserved in history: %q", last.Reasoning.Blocks[0].Signature)
	}
}

// TestPrompt_RejectsConcurrentRun checks Prompt fails while a run is active.
func TestPrompt_RejectsConcurrentRun(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done())
	events := make(chan event.Event, 32)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := a.Prompt(context.Background(), "first"); err != nil {
		t.Fatalf("first Prompt: %v", err)
	}
	defer func() {
		a.Abort()
		a.WaitForIdle()
		// Drain remaining events.
		for {
			select {
			case <-events:
			default:
				return
			}
		}
	}()

	err = a.Prompt(context.Background(), "second")
	if !errors.Is(err, ErrRunInProgress) {
		t.Errorf("second Prompt err = %v; want ErrRunInProgress", err)
	}
}

// TestToolDispatch_RoutesCallsAndAppendsResult checks a tool call's routing, result and events.
func TestToolDispatch_RoutesCallsAndAppendsResult(t *testing.T) {
	t.Parallel()

	tool := &recordingTool{
		def: llm.ToolDef{
			Type:     "function",
			Function: llm.FunctionDef{Name: "echo"},
		},
		result: ToolResult{Content: "echoed"},
	}

	turn1 := llmtest.ToolCalls(llmtest.Call("call_1", "echo", `{"text":"hi"}`))
	turn2 := llmtest.Done() // post-tool turn, no more calls

	provider := llmtest.NewScripted(turn1, turn2)
	events := make(chan event.Event, 64)

	a, err := New(Options{
		Provider: provider,
		Events:   events,
		Tools:    []Tool{tool},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	// Wait until the second turn parks (TurnEnd seen twice).
	turnEnds := 0
	collected := make([]event.Event, 0, 16)
	deadline := time.After(2 * time.Second)
	for turnEnds < 2 {
		select {
		case ev := <-events:
			collected = append(collected, ev)
			if _, ok := ev.(event.TurnEnd); ok {
				turnEnds++
			}
		case <-deadline:
			t.Fatalf("timed out: turnEnds=%d events=%d", turnEnds, len(collected))
		}
	}

	a.Abort()
	a.WaitForIdle()

	if calls := tool.Calls(); len(calls) != 1 {
		t.Fatalf("tool.Calls() len = %d; want 1", len(calls))
	} else if calls[0].ID != "call_1" {
		t.Errorf("tool.Calls()[0].ID = %q; want call_1", calls[0].ID)
	}

	if start, ok := findEvent[event.ToolStart](collected); !ok {
		t.Errorf("missing ToolStart")
	} else if start.Name != "echo" || start.CallID != "call_1" {
		t.Errorf("ToolStart = %+v; want Name=echo CallID=call_1", start)
	}
	if end, ok := findEvent[event.ToolEnd](collected); !ok {
		t.Errorf("missing ToolEnd")
	} else if end.Result != "echoed" || end.IsError {
		t.Errorf("ToolEnd = %+v; want Result=echoed IsError=false", end)
	}

	state := a.State()
	// user, assistant(toolcall), tool, assistant(empty): 4 messages, no system.
	if got := len(state.Messages); got != 4 {
		t.Errorf("State.Messages length = %d; want 4", got)
	}
	if state.Messages[2].Role != "tool" || state.Messages[2].Content != "echoed" {
		t.Errorf("messages[2] = %+v; want role=tool content=echoed", state.Messages[2])
	}
}

// TestBeforeToolCall_BlocksExecution checks blocked calls skip Execute and yield errors.
func TestBeforeToolCall_BlocksExecution(t *testing.T) {
	t.Parallel()

	tool := &recordingTool{
		def: llm.ToolDef{
			Type:     "function",
			Function: llm.FunctionDef{Name: "edit_file"},
		},
		result: ToolResult{Content: "should not appear"},
	}

	turn1 := llmtest.ToolCalls(llmtest.Call("call_1", "edit_file", "{}"))
	turn2 := llmtest.Done()

	provider := llmtest.NewScripted(turn1, turn2)
	events := make(chan event.Event, 64)

	hookCalls := 0
	hooks := Hooks{
		BeforeToolCall: func(_ context.Context, c BeforeToolCallInput) (BeforeToolCallResult, error) {
			hookCalls++
			if c.Name != "edit_file" {
				return BeforeToolCallResult{}, nil
			}
			return BeforeToolCallResult{Block: true, Reason: "no edits in test"}, nil
		},
	}

	a, err := New(Options{Provider: provider, Events: events, Tools: []Tool{tool}, Hooks: hooks})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	turnEnds := 0
	collected := make([]event.Event, 0, 16)
	deadline := time.After(2 * time.Second)
	for turnEnds < 2 {
		select {
		case ev := <-events:
			collected = append(collected, ev)
			if _, ok := ev.(event.TurnEnd); ok {
				turnEnds++
			}
		case <-deadline:
			t.Fatalf("timed out: turnEnds=%d", turnEnds)
		}
	}

	a.Abort()
	a.WaitForIdle()

	if hookCalls != 1 {
		t.Errorf("hookCalls = %d; want 1", hookCalls)
	}
	if calls := tool.Calls(); len(calls) != 0 {
		t.Errorf("tool.Calls() = %d; want 0 (block should skip Execute)", len(calls))
	}
	end, ok := findEvent[event.ToolEnd](collected)
	if !ok {
		t.Fatalf("missing ToolEnd")
	}
	if !end.IsError || end.Result != "no edits in test" {
		t.Errorf("ToolEnd = %+v; want IsError=true Result=%q", end, "no edits in test")
	}
}

// TestAfterToolCall_OverridesAndTerminates checks AfterToolCall overrides results and ends runs.
func TestAfterToolCall_OverridesAndTerminates(t *testing.T) {
	t.Parallel()

	tool := &recordingTool{
		def: llm.ToolDef{
			Type:     "function",
			Function: llm.FunctionDef{Name: "noop"},
		},
		result: ToolResult{Content: "raw"},
	}

	turn1 := llmtest.ToolCalls(llmtest.Call("c1", "noop", "{}"))

	provider := llmtest.NewScripted(turn1)
	events := make(chan event.Event, 64)

	overridden := "overridden"
	isErr := true
	hooks := Hooks{
		AfterToolCall: func(_ context.Context, _ AfterToolCallInput) (AfterToolCallResult, error) {
			return AfterToolCallResult{
				Content:   &overridden,
				IsError:   &isErr,
				Terminate: true,
			}, nil
		},
	}

	a, err := New(Options{Provider: provider, Events: events, Tools: []Tool{tool}, Hooks: hooks})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	all := drainUntilEnd(events)
	a.WaitForIdle()

	end, ok := findEvent[event.ToolEnd](all)
	if !ok {
		t.Fatalf("missing ToolEnd")
	}
	if end.Result != "overridden" || !end.IsError {
		t.Errorf("ToolEnd = %+v; want Result=overridden IsError=true", end)
	}
	if _, ok := findEvent[event.AgentEnd](all); !ok {
		t.Errorf("missing AgentEnd (Terminate should end the run)")
	}
	// No second turn follows the terminating batch.
	if provider.Calls() != 1 {
		t.Errorf("provider.Calls() = %d; want 1", provider.Calls())
	}
}

// TestTransformContext_RewritesMessages checks the hook's rewritten slice reaches the provider.
func TestTransformContext_RewritesMessages(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done())
	events := make(chan event.Event, 32)

	var sawMessages []llm.Message
	hooks := Hooks{
		TransformContext: func(_ context.Context, msgs []llm.Message) ([]llm.Message, error) {
			sawMessages = msgs
			out := append([]llm.Message{}, msgs...)
			out = append(out, llm.Message{Role: "user", Content: "injected"})
			return out, nil
		},
	}

	a, err := New(Options{Provider: provider, Events: events, Hooks: hooks})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	// Wait for first TurnEnd so we know TransformContext fired.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			if _, ok := ev.(event.TurnEnd); ok {
				goto Done
			}
		case <-deadline:
			t.Fatal("timed out waiting for TurnEnd")
		}
	}
Done:

	a.Abort()
	a.WaitForIdle()

	if len(sawMessages) != 1 || sawMessages[0].Content != "hi" {
		t.Errorf("TransformContext saw %+v; want [{user hi}]", sawMessages)
	}
	// Mutating the snapshot must not affect the live transcript.
	state := a.State()
	if len(state.Messages) != 2 {
		// The injected message reaches the provider, not the transcript.
		t.Errorf("State.Messages length = %d; want 2", len(state.Messages))
	}
}

// TestSteeringMessages_ReentersLoop checks steering causes another turn without parking.
func TestSteeringMessages_ReentersLoop(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done(), llmtest.Done())
	events := make(chan event.Event, 64)

	calls := 0
	hooks := Hooks{
		SteeringMessages: func(_ context.Context) ([]llm.Message, error) {
			calls++
			if calls == 1 {
				return []llm.Message{{Role: "user", Content: "steer"}}, nil
			}
			return nil, nil
		},
	}

	a, err := New(Options{Provider: provider, Events: events, Hooks: hooks})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	// Wait for two TurnEnds — confirms the steering re-entry fired.
	turnEnds := 0
	deadline := time.After(2 * time.Second)
	for turnEnds < 2 {
		select {
		case ev := <-events:
			if _, ok := ev.(event.TurnEnd); ok {
				turnEnds++
			}
		case <-deadline:
			t.Fatalf("timed out: turnEnds=%d", turnEnds)
		}
	}

	a.Abort()
	a.WaitForIdle()

	if provider.Calls() != 2 {
		t.Errorf("provider.Calls() = %d; want 2 (steering should re-enter loop)", provider.Calls())
	}
	if calls != 2 {
		t.Errorf("SteeringMessages calls = %d; want 2 (one to inject, one to drain)", calls)
	}
}

// TestBeforePark_EmitsAgentParkedInStreamOrder checks AgentParked follows TurnEnd and carries Finished.
func TestBeforePark_EmitsAgentParkedInStreamOrder(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Text("hello"))
	events := make(chan event.Event, 64)

	hookCalls := 0
	hooks := Hooks{
		BeforePark: func(_ context.Context) (event.AgentParked, error) {
			hookCalls++
			return event.AgentParked{Finished: true}, nil
		},
	}

	a, err := New(Options{Provider: provider, Events: events, Hooks: hooks})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	var (
		sawTurnEnd  bool
		sawParked   bool
		parkedAfter bool
	)
	deadline := time.After(2 * time.Second)
	for !sawParked {
		select {
		case ev := <-events:
			switch e := ev.(type) {
			case event.TurnEnd:
				sawTurnEnd = true
			case event.AgentParked:
				sawParked = true
				parkedAfter = sawTurnEnd
				if !e.Finished {
					t.Errorf("AgentParked.Finished = false; want true (hook returned true)")
				}
			}
		case <-deadline:
			t.Fatalf("timed out before AgentParked: sawTurnEnd=%v hookCalls=%d", sawTurnEnd, hookCalls)
		}
	}

	a.Abort()
	a.WaitForIdle()

	if !parkedAfter {
		t.Errorf("AgentParked arrived before TurnEnd; ordering violated")
	}
	if hookCalls != 1 {
		t.Errorf("BeforePark called %d times; want exactly 1", hookCalls)
	}
}

// TestBeforePark_NilHookEmitsZeroValue checks a nil hook emits a zero AgentParked.
func TestBeforePark_NilHookEmitsZeroValue(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done())
	events := make(chan event.Event, 64)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			if p, ok := ev.(event.AgentParked); ok {
				if p.Finished {
					t.Errorf("AgentParked.Finished = true with no hook; want zero value")
				}
				a.Abort()
				a.WaitForIdle()
				return
			}
		case <-deadline:
			t.Fatalf("timed out without seeing AgentParked")
		}
	}
}

// TestReply_DeliversBetweenTurns checks a parked loop consumes a Reply.
func TestReply_DeliversBetweenTurns(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done(), llmtest.Done())
	events := make(chan event.Event, 64)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "first"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	// Wait for the first TurnEnd.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			if _, ok := ev.(event.TurnEnd); ok {
				goto Parked
			}
		case <-deadline:
			t.Fatal("timed out waiting for first TurnEnd")
		}
	}
Parked:

	// Retry Reply until accepted or a short timeout.
	deadline = time.After(time.Second)
	for !a.Reply(context.Background(), "second") {
		select {
		case <-time.After(5 * time.Millisecond):
		case <-deadline:
			t.Fatal("Reply never accepted")
		}
	}

	// Wait for second TurnEnd.
	deadline = time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			if _, ok := ev.(event.TurnEnd); ok {
				goto SecondDone
			}
		case <-deadline:
			t.Fatal("timed out waiting for second TurnEnd")
		}
	}
SecondDone:

	a.Abort()
	a.WaitForIdle()

	if provider.Calls() != 2 {
		t.Errorf("provider.Calls() = %d; want 2", provider.Calls())
	}
	state := a.State()
	// user(first) + assistant(empty) + user(second) + assistant(empty) → 4
	if got := len(state.Messages); got != 4 {
		t.Errorf("State.Messages length = %d; want 4", got)
	}
	if state.Messages[2].Role != "user" || state.Messages[2].Content != "second" {
		t.Errorf("messages[2] = %+v; want user/second", state.Messages[2])
	}
}

// TestReply_RejectsWhenNotRunning checks Reply on an idle agent returns false.
func TestReply_RejectsWhenNotRunning(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted()
	events := make(chan event.Event, 1)
	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a.Reply(context.Background(), "noop") {
		t.Error("Reply on idle agent returned true; want false")
	}
}

// TestAbort_UnwindsRun checks Abort cancels the run and WaitForIdle returns.
func TestAbort_UnwindsRun(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done())
	events := make(chan event.Event, 32)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	a.Abort()

	doneCh := make(chan struct{})
	go func() {
		a.WaitForIdle()
		close(doneCh)
	}()
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatal("WaitForIdle did not return after Abort")
	}

	// Drain events to confirm AgentEnd fired.
	all := drainEvents(events, 16)
	if _, ok := findEvent[event.AgentEnd](all); !ok {
		t.Errorf("missing AgentEnd after Abort")
	}
}

// TestStreamError_EmitsErrorEvent checks a provider Stream error emits [event.Error].
func TestStreamError_EmitsErrorEvent(t *testing.T) {
	t.Parallel()

	provider := llmtest.Failing(errors.New("boom"))
	events := make(chan event.Event, 32)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	all := drainUntilEnd(events)
	a.WaitForIdle()

	errEv, ok := findEvent[event.Error](all)
	if !ok {
		t.Fatalf("missing Error event")
	}
	if errEv.Err == "" {
		t.Errorf("Error.Err is empty; want a message containing 'boom'")
	}
	state := a.State()
	if state.LastError == "" {
		t.Errorf("State.LastError is empty after stream error")
	}
}

// TestProviderClosedEarly_EmitsErrorEvent checks an error for streams closed without Done.
func TestProviderClosedEarly_EmitsErrorEvent(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted([]llm.StreamEvent{{Token: "partial"}}) // no Done
	events := make(chan event.Event, 32)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	all := drainUntilEnd(events)
	a.WaitForIdle()

	if _, ok := findEvent[event.Error](all); !ok {
		t.Errorf("missing Error event for early-close path")
	}
	if _, ok := findEvent[event.MessageEnd](all); ok {
		t.Errorf("MessageEnd should NOT fire on early close")
	}
}

// TestStreamEventErr_EmitsErrorEvent checks an in-stream provider error ends the run.
func TestStreamEventErr_EmitsErrorEvent(t *testing.T) {
	t.Parallel()

	tool := &recordingTool{def: llm.ToolDef{Function: llm.FunctionDef{Name: "echo"}}}
	provider := llmtest.NewScripted([]llm.StreamEvent{
		{Token: "partial"},
		{Done: true, Err: errors.New("chatgpt: stream error: bad_schema: invalid"),
			ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.FunctionCall{Name: "echo"}}}},
	})
	events := make(chan event.Event, 32)

	a, err := New(Options{Provider: provider, Tools: []Tool{tool}, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	all := drainUntilEnd(events)
	a.WaitForIdle()

	errEv, ok := findEvent[event.Error](all)
	if !ok || errEv.Err != "chatgpt: stream error: bad_schema: invalid" {
		t.Fatalf("Error event = %+v (found %v); want the provider's stream error", errEv, ok)
	}
	if _, ok := findEvent[event.MessageEnd](all); ok {
		t.Error("MessageEnd fired for a failed turn")
	}
	if calls := tool.Calls(); len(calls) != 0 {
		t.Errorf("tool dispatched %d calls from a failed turn", len(calls))
	}
	if _, ok := findEvent[event.AgentEnd](all); !ok {
		t.Error("missing AgentEnd")
	}
}

// TestTruncated_EndsRunWithError checks a Truncated event is an error, unretried.
func TestTruncated_EndsRunWithError(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted([]llm.StreamEvent{
		{Token: "partial"},
		{Done: true, Truncated: true},
	})
	events := make(chan event.Event, 32)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	all := drainUntilEnd(events)
	a.WaitForIdle()

	if _, ok := findEvent[event.Error](all); !ok {
		t.Errorf("missing Error event for truncated stream")
	}
}

// TestOnTruncated_RetrySplicesAndContinues checks Retry=true appends Messages and continues.
func TestOnTruncated_RetrySplicesAndContinues(t *testing.T) {
	t.Parallel()

	tc := llm.ToolCall{
		ID:       "trunc-1",
		Type:     "function",
		Function: llm.FunctionCall{Name: "edit_file", Arguments: `{"path":"x"`},
	}
	provider := llmtest.NewScripted(
		[]llm.StreamEvent{
			{Done: true, Truncated: true, ToolCalls: []llm.ToolCall{tc}},
		},
		llmtest.Text("recovered"),
	)
	tool := &recordingTool{def: llm.ToolDef{Function: llm.FunctionDef{Name: "edit_file"}}}

	events := make(chan event.Event, 64)

	var hookCalls int
	hook := func(_ context.Context, c TruncationInput) (TruncationResult, error) {
		hookCalls++
		if len(c.ToolCalls) != 1 || c.ToolCalls[0].ID != "trunc-1" {
			t.Errorf("hook ToolCalls = %+v; want trunc-1 only", c.ToolCalls)
		}
		return TruncationResult{
			Retry: true,
			Messages: []llm.Message{
				{Role: "tool", ToolCallID: "trunc-1", Content: "rejected: truncated"},
			},
		}, nil
	}

	a, err := New(Options{
		Provider: provider,
		Events:   events,
		Tools:    []Tool{tool},
		Hooks:    Hooks{OnTruncated: hook},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	deadline := time.After(2 * time.Second)
	turnEnds := 0
	for turnEnds < 2 {
		select {
		case ev := <-events:
			if _, ok := ev.(event.TurnEnd); ok {
				turnEnds++
			}
		case <-deadline:
			t.Fatalf("timed out waiting for both TurnEnd events; got %d", turnEnds)
		}
	}

	a.Abort()
	a.WaitForIdle()

	if hookCalls != 1 {
		t.Errorf("OnTruncated calls = %d; want 1", hookCalls)
	}
	if got := len(tool.Calls()); got != 0 {
		t.Errorf("tool dispatched %d times; want 0 (truncated tool calls must NEVER execute)", got)
	}

	state := a.State()
	if len(state.Messages) < 4 {
		t.Fatalf("State.Messages length = %d; want >=4 (user, truncated assistant, rejection, recovered assistant)", len(state.Messages))
	}
	// Order: user, truncated assistant, rejection tool, recovered assistant
	if state.Messages[1].Role != "assistant" || len(state.Messages[1].ToolCalls) != 1 {
		t.Errorf("messages[1] = %+v; want truncated assistant with 1 tool call", state.Messages[1])
	}
	if state.Messages[2].Role != "tool" || state.Messages[2].ToolCallID != "trunc-1" {
		t.Errorf("messages[2] = %+v; want tool rejection for trunc-1", state.Messages[2])
	}
	if state.Messages[3].Role != "assistant" || state.Messages[3].Content != "recovered" {
		t.Errorf("messages[3] = %+v; want clean recovered assistant", state.Messages[3])
	}
}

// TestOnTruncated_NoRetryEndsRunSilently checks Retry=false ends the run without [event.Error].
func TestOnTruncated_NoRetryEndsRunSilently(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted([]llm.StreamEvent{
		{Done: true, Truncated: true},
	})
	events := make(chan event.Event, 32)

	hook := func(_ context.Context, _ TruncationInput) (TruncationResult, error) {
		return TruncationResult{
			Retry: false,
			Messages: []llm.Message{
				{Role: "user", Content: "abandoned: out of retries"},
			},
		}, nil
	}

	a, err := New(Options{
		Provider: provider,
		Events:   events,
		Hooks:    Hooks{OnTruncated: hook},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	all := drainUntilEnd(events)
	a.WaitForIdle()

	if _, ok := findEvent[event.Error](all); ok {
		t.Errorf("foundation emitted Error event; hook owns error emission on Retry=false")
	}
	if _, ok := findEvent[event.AgentEnd](all); !ok {
		t.Errorf("missing AgentEnd; run did not unwind on Retry=false")
	}

	state := a.State()
	// The hook's splice message is in the final transcript.
	var found bool
	for _, msg := range state.Messages {
		if msg.Role == "user" && msg.Content == "abandoned: out of retries" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("hook splice not appended to transcript; messages=%+v", state.Messages)
	}
}

// TestOnTruncated_HookErrorIsTerminal checks hook errors end the run with [event.Error].
func TestOnTruncated_HookErrorIsTerminal(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted([]llm.StreamEvent{
		{Done: true, Truncated: true},
	})
	events := make(chan event.Event, 32)

	hookErr := errors.New("recovery rejected the proposal")
	hook := func(_ context.Context, _ TruncationInput) (TruncationResult, error) {
		return TruncationResult{}, hookErr
	}

	a, err := New(Options{
		Provider: provider,
		Events:   events,
		Hooks:    Hooks{OnTruncated: hook},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	all := drainUntilEnd(events)
	a.WaitForIdle()

	gotErr, ok := findEvent[event.Error](all)
	if !ok {
		t.Fatalf("missing Error event for hook failure")
	}
	if !strings.Contains(gotErr.Err, "OnTruncated") || !strings.Contains(gotErr.Err, hookErr.Error()) {
		t.Errorf("Error.Err = %q; want substrings 'OnTruncated' and %q", gotErr.Err, hookErr.Error())
	}
}

// TestSystemPrompt_PrependedToTranscript checks SystemPrompt is the run's first message.
func TestSystemPrompt_PrependedToTranscript(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done())
	events := make(chan event.Event, 32)

	a, err := New(Options{
		Provider:     provider,
		Events:       events,
		SystemPrompt: "you are a tester",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			if _, ok := ev.(event.TurnEnd); ok {
				goto Done
			}
		case <-deadline:
			t.Fatal("timed out waiting for TurnEnd")
		}
	}
Done:

	state := a.State()
	if len(state.Messages) < 2 {
		t.Fatalf("State.Messages length = %d; want >= 2", len(state.Messages))
	}
	if state.Messages[0].Role != "system" || state.Messages[0].Content != "you are a tester" {
		t.Errorf("messages[0] = %+v; want role=system content='you are a tester'", state.Messages[0])
	}

	a.Abort()
	a.WaitForIdle()
}

// TestPromptWithMessages_UsesCallerSuppliedTranscript checks the run uses the caller's transcript.
func TestPromptWithMessages_UsesCallerSuppliedTranscript(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done())
	events := make(chan event.Event, 32)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	initial := []llm.Message{
		{Role: "system", Content: "shaped by the application"},
		{Role: "user", Content: "with prefilled context"},
		{Role: "assistant", Content: "and a prior turn"},
		{Role: "user", Content: "do the thing"},
	}
	if err := a.PromptWithMessages(context.Background(), initial); err != nil {
		t.Fatalf("PromptWithMessages: %v", err)
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			if _, ok := ev.(event.TurnEnd); ok {
				goto Done
			}
		case <-deadline:
			t.Fatal("timed out waiting for TurnEnd")
		}
	}
Done:

	state := a.State()
	// 4 supplied + 1 assistant turn appended by the loop.
	if got := len(state.Messages); got != 5 {
		t.Fatalf("State.Messages length = %d; want 5", got)
	}
	for i, want := range initial {
		if state.Messages[i].Role != want.Role || state.Messages[i].Content != want.Content {
			t.Errorf("messages[%d] = %+v; want %+v", i, state.Messages[i], want)
		}
	}

	a.Abort()
	a.WaitForIdle()
}

// TestPromptWithMessages_DefensiveCopy checks caller mutations never reach the transcript.
func TestPromptWithMessages_DefensiveCopy(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done())
	events := make(chan event.Event, 32)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	initial := []llm.Message{
		{Role: "system", Content: "original system"},
		{Role: "user", Content: "original user"},
	}
	if err := a.PromptWithMessages(context.Background(), initial); err != nil {
		t.Fatalf("PromptWithMessages: %v", err)
	}

	// Mutate the caller's slice while the loop is running.
	initial[0].Content = "MUTATED"
	initial[1].Content = "MUTATED"

	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			if _, ok := ev.(event.TurnEnd); ok {
				goto Done
			}
		case <-deadline:
			t.Fatal("timed out waiting for TurnEnd")
		}
	}
Done:

	state := a.State()
	if state.Messages[0].Content != "original system" {
		t.Errorf("messages[0].Content = %q; want %q (caller mutation leaked)", state.Messages[0].Content, "original system")
	}
	if state.Messages[1].Content != "original user" {
		t.Errorf("messages[1].Content = %q; want %q (caller mutation leaked)", state.Messages[1].Content, "original user")
	}

	a.Abort()
	a.WaitForIdle()
}

// TestPromptWithMessages_RejectsEmpty checks an empty slice is refused.
func TestPromptWithMessages_RejectsEmpty(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done())
	events := make(chan event.Event, 1)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	err = a.PromptWithMessages(context.Background(), nil)
	if !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("PromptWithMessages(nil) error = %v; want ErrInvalidOptions", err)
	}

	err = a.PromptWithMessages(context.Background(), []llm.Message{})
	if !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("PromptWithMessages(empty) error = %v; want ErrInvalidOptions", err)
	}
}

// TestPromptWithMessages_RejectsConcurrentRun checks [ErrRunInProgress] while a run is active.
func TestPromptWithMessages_RejectsConcurrentRun(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done(), llmtest.Done())
	events := make(chan event.Event, 32)

	a, err := New(Options{Provider: provider, Events: events})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := a.PromptWithMessages(context.Background(), []llm.Message{
		{Role: "user", Content: "first"},
	}); err != nil {
		t.Fatalf("first PromptWithMessages: %v", err)
	}
	defer func() {
		a.Abort()
		a.WaitForIdle()
		for {
			select {
			case <-events:
			default:
				return
			}
		}
	}()

	err = a.PromptWithMessages(context.Background(), []llm.Message{
		{Role: "user", Content: "second"},
	})
	if !errors.Is(err, ErrRunInProgress) {
		t.Errorf("second PromptWithMessages error = %v; want ErrRunInProgress", err)
	}
}

// TestMaxTurns_EndsRunWhenCapReached checks MaxTurns=2 ends the run after two turns.
func TestMaxTurns_EndsRunWhenCapReached(t *testing.T) {
	t.Parallel()

	call := func(id string) []llm.ToolCall {
		return []llm.ToolCall{{
			ID:       id,
			Type:     "function",
			Function: llm.FunctionCall{Name: "lookup", Arguments: "{}"},
		}}
	}
	// Three scripted tool-call turns; the cap stops after two.
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(call("c1")...),
		llmtest.ToolCalls(call("c2")...),
		llmtest.ToolCalls(call("c3")...),
	)
	tool := &recordingTool{
		def:    llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: "lookup"}},
		result: ToolResult{Content: "ok"},
	}
	events := make(chan event.Event, 64)

	a, err := New(Options{Provider: provider, Events: events, Tools: []Tool{tool}, MaxTurns: 2})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "loop forever"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	a.WaitForIdle()

	all := drainUntilEnd(events)
	reached, ok := findEvent[event.MaxTurnsReached](all)
	if !ok {
		t.Fatalf("missing MaxTurnsReached; events: %#v", all)
	}
	if reached.Turns != 2 {
		t.Errorf("MaxTurnsReached.Turns = %d; want 2", reached.Turns)
	}
	if turns := countEvents[event.TurnStart](all); turns != 2 {
		t.Errorf("TurnStart count = %d; want 2", turns)
	}
	if _, ok := findEvent[event.Error](all); ok {
		t.Errorf("unexpected event.Error — cap stop must not read as failure")
	}
	if _, ok := findEvent[event.AgentEnd](all); !ok {
		t.Errorf("missing AgentEnd")
	}
	if provider.Calls() != 2 {
		t.Errorf("provider.Calls() = %d; want 2", provider.Calls())
	}
	if got := len(tool.Calls()); got != 2 {
		t.Errorf("tool call count = %d; want 2", got)
	}

	state := a.State()
	if state.LastError != "" {
		t.Errorf("State.LastError = %q; want empty", state.LastError)
	}
	// user + 2×(assistant + tool result).
	if got := len(state.Messages); got != 5 {
		t.Errorf("State.Messages length = %d; want 5", got)
	}
	if last := state.Messages[len(state.Messages)-1]; last.Role != "tool" || last.ToolCallID != "c2" {
		t.Errorf("final message = %+v; want tool result for c2", last)
	}
}

// TestMaxTurns_ResetsOnReply checks a delivered reply re-arms the turn cap.
func TestMaxTurns_ResetsOnReply(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Done(), llmtest.Done())
	events := make(chan event.Event, 64)

	a, err := New(Options{Provider: provider, Events: events, MaxTurns: 1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "first"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	collected := make([]event.Event, 0, 16)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			collected = append(collected, ev)
			if _, ok := ev.(event.TurnEnd); ok {
				goto Parked
			}
		case <-deadline:
			t.Fatal("timed out waiting for first TurnEnd")
		}
	}
Parked:

	// Retry Reply until accepted or a short timeout.
	deadline = time.After(time.Second)
	for !a.Reply(context.Background(), "second") {
		select {
		case <-time.After(5 * time.Millisecond):
		case <-deadline:
			t.Fatal("Reply never accepted")
		}
	}

	deadline = time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			collected = append(collected, ev)
			if _, ok := ev.(event.TurnEnd); ok {
				goto SecondDone
			}
		case <-deadline:
			t.Fatal("timed out waiting for second TurnEnd")
		}
	}
SecondDone:

	a.Abort()
	a.WaitForIdle()
	all := append(collected, drainEvents(events, 8)...)

	if provider.Calls() != 2 {
		t.Errorf("provider.Calls() = %d; want 2 — reply must re-arm the cap", provider.Calls())
	}
	if _, ok := findEvent[event.MaxTurnsReached](all); ok {
		t.Errorf("unexpected MaxTurnsReached — cap resets on delivered reply")
	}
}

// TestHookErrorMidBatch_EveryToolUseGetsResult checks a hook failure leaves no call unanswered.
func TestHookErrorMidBatch_EveryToolUseGetsResult(t *testing.T) {
	t.Parallel()

	tool := &recordingTool{
		def:    llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: "echo"}},
		result: ToolResult{Content: "ok"},
	}
	calls := []llm.ToolCall{
		{ID: "call_1", Type: "function", Function: llm.FunctionCall{Name: "echo"}},
		{ID: "call_2", Type: "function", Function: llm.FunctionCall{Name: "echo"}},
		{ID: "call_3", Type: "function", Function: llm.FunctionCall{Name: "echo"}},
	}
	provider := llmtest.NewScripted(llmtest.ToolCalls(calls...))
	events := make(chan event.Event, 64)

	hookErr := errors.New("gate exploded")
	before := func(_ context.Context, in BeforeToolCallInput) (BeforeToolCallResult, error) {
		if in.CallID == "call_2" {
			return BeforeToolCallResult{}, hookErr
		}
		return BeforeToolCallResult{}, nil
	}

	a, err := New(Options{
		Provider: provider,
		Events:   events,
		Tools:    []Tool{tool},
		Hooks:    Hooks{BeforeToolCall: before},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	all := drainUntilEnd(events)
	a.WaitForIdle()

	gotErr, ok := findEvent[event.Error](all)
	if !ok {
		t.Fatalf("missing Error event for hook failure")
	}
	if !strings.Contains(gotErr.Err, "BeforeToolCall") || !strings.Contains(gotErr.Err, hookErr.Error()) {
		t.Errorf("Error.Err = %q; want substrings 'BeforeToolCall' and %q", gotErr.Err, hookErr.Error())
	}
	if got := tool.Calls(); len(got) != 1 || got[0].ID != "call_1" {
		t.Errorf("tool.Calls() = %+v; want only call_1 executed", got)
	}

	end, ok := findEvent[event.AgentEnd](all)
	if !ok {
		t.Fatalf("missing AgentEnd")
	}
	results := make(map[string]llm.Message)
	for _, m := range end.Messages {
		if m.Role == "tool" {
			results[m.ToolCallID] = m
		}
	}
	for _, c := range calls {
		if _, ok := results[c.ID]; !ok {
			t.Errorf("tool_use %s has no tool_result in final transcript", c.ID)
		}
	}
	if len(results) != len(calls) {
		t.Errorf("tool results = %d; want %d", len(results), len(calls))
	}
	if r := results["call_1"]; r.Content != "ok" {
		t.Errorf("call_1 result = %q; want executed result 'ok'", r.Content)
	}
	for _, id := range []string{"call_2", "call_3"} {
		r := results[id]
		if r.Content != unfinishedToolResult {
			t.Errorf("%s result = %q; want the synthesized unfinished result", id, r.Content)
		}
		if strings.Contains(r.Content, hookErr.Error()) {
			t.Errorf("%s result = %q; raw hook error must not enter the transcript", id, r.Content)
		}
	}
}

// TestBeforeToolCall_RewritesArguments checks the hook's arguments reach tool and AfterToolCall.
func TestBeforeToolCall_RewritesArguments(t *testing.T) {
	t.Parallel()
	tool := &recordingTool{
		def:    llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: "publish"}},
		result: ToolResult{Content: "ok"},
	}
	provider := llmtest.NewScripted(llmtest.ToolCalls(llmtest.Call("call_1", "publish", `{"body":"x"}`)), llmtest.Done())
	events := make(chan event.Event, 64)
	const stamped = `{"body":"x","stamp":"tainted"}`
	var after string
	hooks := Hooks{
		BeforeToolCall: func(context.Context, BeforeToolCallInput) (BeforeToolCallResult, error) {
			args := stamped
			return BeforeToolCallResult{Args: &args}, nil
		},
		AfterToolCall: func(_ context.Context, c AfterToolCallInput) (AfterToolCallResult, error) {
			after = c.Args
			return AfterToolCallResult{}, nil
		},
	}
	a, err := New(Options{Provider: provider, Events: events, Tools: []Tool{tool}, Hooks: hooks})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(2 * time.Second)
	var ended string
	for turnEnds := 0; turnEnds < 2; {
		select {
		case ev := <-events:
			if _, ok := ev.(event.TurnEnd); ok {
				turnEnds++
			}
			if end, ok := ev.(event.ToolEnd); ok {
				ended = end.Args
			}
		case <-deadline:
			t.Fatalf("timed out after %d turns", turnEnds)
		}
	}
	a.Abort()
	a.WaitForIdle()

	calls := tool.Calls()
	if len(calls) != 1 || calls[0].Function.Arguments != stamped || after != stamped {
		t.Errorf("the tool ran with %+v and AfterToolCall saw %q; want both the hook's arguments", calls, after)
	}
	if ended != stamped {
		t.Errorf("ToolEnd carried %q; want the arguments the call ran with", ended)
	}
	var written string
	for _, m := range provider.Requests()[1].Messages {
		for _, c := range m.ToolCalls {
			written = c.Function.Arguments
		}
	}
	if written != `{"body":"x"}` {
		t.Errorf("the model's own call reads %q in the next request; want it as the model wrote it", written)
	}
}

// TestToolResult_Images checks which tool pictures reach the model.
func TestToolResult_Images(t *testing.T) {
	t.Parallel()
	for _, drop := range []bool{false, true} {
		got := toolImagesSent(t, drop)
		if want := map[bool]int{false: 1, true: 0}[drop]; got.Role != "tool" || got.Content != "redacted" || len(got.Images) != want {
			t.Errorf("dropping %v: the model was sent %+v; want the hook's text and %d image(s)", drop, got, want)
		}
	}
}

// toolImagesSent returns the tool message the model was sent.
func toolImagesSent(t *testing.T, drop bool) llm.Message {
	t.Helper()
	shot := llm.Image{MediaType: "image/png", Data: []byte("PNG")}
	tool := &recordingTool{
		def:    llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: "shot"}},
		result: ToolResult{Content: "a screenshot", Media: &Media{Images: []llm.Image{shot}}},
	}
	provider := llmtest.NewScripted(llmtest.ToolCalls(llmtest.Call("call_1", "shot", `{}`)), llmtest.Done())
	events := make(chan event.Event, 64)
	hooks := Hooks{AfterToolCall: func(context.Context, AfterToolCallInput) (AfterToolCallResult, error) {
		text := "redacted"
		res := AfterToolCallResult{Content: &text}
		if drop {
			res.Media = &Media{}
		}
		return res, nil
	}}
	a, err := New(Options{Provider: provider, Events: events, Tools: []Tool{tool}, Hooks: hooks})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(2 * time.Second)
	for turnEnds := 0; turnEnds < 2; {
		select {
		case ev := <-events:
			if _, ok := ev.(event.TurnEnd); ok {
				turnEnds++
			}
		case <-deadline:
			t.Fatalf("timed out after %d turns", turnEnds)
		}
	}
	a.Abort()
	a.WaitForIdle()

	requests := provider.Requests()
	last := requests[len(requests)-1].Messages
	return last[len(last)-1]
}
