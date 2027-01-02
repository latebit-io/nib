package kit

import (
	"context"
	"errors"
	"strconv"
	"testing"

	agentevent "github.com/latebit-io/nib/agent/event"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmtest"
	"github.com/latebit-io/nib/kit/event"
	"github.com/latebit-io/nib/kit/eventbus"
)

// TestIsStreamingEvent locks kit's layer-owned classifier.
func TestIsStreamingEvent(t *testing.T) {
	tests := []struct {
		ev   event.Event
		want bool
	}{
		{event.AgentToken{}, true},
		{event.AgentTurnUsage{}, true},
		{event.AgentThought{}, true},
		{event.AgentError{}, false},
		{event.AgentDone{}, false},
		{event.AgentTurnStart{}, false},
	}
	for _, test := range tests {
		if got := isStreamingEvent(test.ev); got != test.want {
			t.Errorf("isStreamingEvent(%T) = %t; want %t", test.ev, got, test.want)
		}
	}
}

// TestAgentSubscribeDelegatesPolicyAndErrors verifies the kit facade.
func TestAgentSubscribeDelegatesPolicyAndErrors(t *testing.T) {
	a := &Agent{bus: eventbus.New(isStreamingEvent)}
	sub, err := a.Subscribe(SubscribeOptions{BufferSize: 1})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	a.bus.Publish(event.AgentToken{Text: "first"})
	a.bus.Publish(event.AgentToken{Text: "dropped"})
	if got := sub.Drops(); got != 1 {
		t.Errorf("Drops = %d; want 1", got)
	}

	if _, err := a.Subscribe(SubscribeOptions{OnControlFull: DropPolicy(99)}); !errors.Is(err, ErrInvalidPolicy) {
		t.Errorf("invalid policy error = %v; want ErrInvalidPolicy", err)
	}
	a.bus.Close()
	if _, err := a.Subscribe(SubscribeOptions{}); !errors.Is(err, ErrClosed) {
		t.Errorf("Subscribe after bus close error = %v; want ErrClosed", err)
	}
}

// TestAgentFlush checks a hook finds its own call already delivered.
func TestAgentFlush(t *testing.T) {
	var a *Agent
	var sub *Subscription
	var missed int
	hooks := Hooks{BeforeToolCall: func(ctx context.Context, in BeforeToolCallInput) (BeforeToolCallResult, error) {
		if err := a.Flush(ctx); err != nil {
			return BeforeToolCallResult{}, err
		}
		for {
			select {
			case ev := <-sub.Events():
				if call, ok := ev.(event.AgentToolCall); ok && call.CallID == in.CallID {
					return BeforeToolCallResult{}, nil
				}
			default:
				missed++
				return BeforeToolCallResult{}, nil
			}
		}
	}}
	var turns [][]llm.StreamEvent
	for i := range 100 {
		turns = append(turns, llmtest.ToolCalls(llmtest.Call(strconv.Itoa(i), "none", `{}`)))
	}
	a, err := New(Config{Provider: llmtest.NewScripted(append(turns, llmtest.Text("done"))...), Toolset: Toolset{
		Tools: []Tool{NewTool("none", "Does nothing.", func(context.Context, struct{}) (string, error) { return "", nil })}, Hooks: hooks,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	if sub, err = a.Subscribe(SubscribeOptions{BufferSize: 256}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Run(t.Context(), []llm.Message{{Role: "user", Content: "go"}}); err != nil {
		t.Fatal(err)
	}
	if missed > 0 {
		t.Errorf("%d of 100 calls were not delivered after Flush", missed)
	}
}

// countedWaits is a context that reports its second wait.
type countedWaits struct {
	context.Context
	calls  int
	second chan struct{}
}

func (c *countedWaits) Done() <-chan struct{} {
	if c.calls++; c.calls == 2 {
		close(c.second)
	}
	return c.Context.Done()
}

// TestAgentFlush_Ends checks Flush returns when nothing can be delivered.
func TestAgentFlush_Ends(t *testing.T) {
	a, err := New(Config{Provider: llmtest.NewScripted()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	sub, err := a.Subscribe(SubscribeOptions{BufferSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	// The second event waits for room in the inbox.
	a.foundationEvents <- agentevent.TurnStart{}
	a.foundationEvents <- agentevent.TurnStart{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waits := &countedWaits{Context: ctx, second: make(chan struct{})}
	flushed := make(chan error, 1)
	go func() { flushed <- a.Flush(waits) }()
	select {
	case err := <-flushed:
		t.Fatalf("Flush with a full inbox = %v before its context ended", err)
	case <-waits.second: // its place is taken; it waits to be reached
	}
	cancel()
	if err := <-flushed; !errors.Is(err, context.Canceled) {
		t.Errorf("Flush = %v; want context.Canceled", err)
	}
	sub.Close()
	a.Close()
	if err := a.Flush(t.Context()); !errors.Is(err, ErrClosed) {
		t.Errorf("Flush on a closed agent = %v; want ErrClosed", err)
	}
}
