package agent

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/latebit-io/nib/agent/event"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmtest"
)

var echoCall = llmtest.Call("c1", "echo", "{}")

// slowEcho echoes only once the run ctx is done.
type slowEcho struct{ namedTool }

func (slowEcho) Execute(ctx context.Context, _ llm.ToolCall) ToolResult {
	<-ctx.Done()
	return ToolResult{Content: "late"}
}

// reaction lets a test act on a run's events.
type reaction func(ev event.Event, a *Agent, cancel context.CancelFunc)

// on returns a reaction running do on T events.
func on[T event.Event](do func(a *Agent, cancel context.CancelFunc)) reaction {
	return func(ev event.Event, a *Agent, cancel context.CancelFunc) {
		if _, ok := ev.(T); ok {
			do(a, cancel)
		}
	}
}

// runToEnd runs seed and returns AgentEnd and earlier events.
func runToEnd(t *testing.T, opts Options, seed []llm.Message, react reaction) (event.AgentEnd, []event.Event) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	events := make(chan event.Event, 64)
	opts.Events = events
	if opts.Tools == nil {
		opts.Tools = []Tool{namedTool{name: "echo"}}
	}
	a, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.PromptWithMessages(ctx, seed); err != nil {
		t.Fatalf("PromptWithMessages: %v", err)
	}

	var all []event.Event
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-events:
			if react != nil {
				react(ev, a, cancel)
			}
			if end, ok := ev.(event.AgentEnd); ok {
				a.WaitForIdle()
				return end, all
			}
			all = append(all, ev)
		case <-deadline:
			t.Fatalf("no AgentEnd before the deadline; got %d events", len(all))
		}
	}
}

var question = []llm.Message{{Role: "user", Content: "go"}}

// toolResults returns the transcript's tool messages as "id=content".
func toolResults(msgs []llm.Message) []string {
	var out []string
	for _, m := range msgs {
		if m.Role == "tool" {
			out = append(out, m.ToolCallID+"="+m.Content)
		}
	}
	return out
}

// TestAgentEnd_Reason checks AgentEnd's reason on every exit path.
func TestAgentEnd_Reason(t *testing.T) {
	t.Parallel()

	failing := errors.New("boom")
	abort := func(a *Agent, _ context.CancelFunc) { a.Abort() }
	cancelCaller := func(_ *Agent, cancel context.CancelFunc) { cancel() }
	tests := []struct {
		name string
		opts Options
		// react ends a run that would not end itself.
		react     reaction
		want      event.EndReason
		wantError bool
	}{
		{
			name: "one-shot run finishes",
			opts: Options{Provider: llmtest.NewScripted(llmtest.Text("done")), OneShot: true},
			want: event.EndCompleted,
		},
		{
			// The run is cancelled after its work is done.
			name: "one-shot run aborted at its last step",
			opts: Options{
				Provider: llmtest.NewScripted(llmtest.Done()),
				Hooks: Hooks{SteeringMessages: func(ctx context.Context) ([]llm.Message, error) {
					<-ctx.Done()
					return nil, nil
				}},
				OneShot: true,
			},
			react: on[event.TurnEnd](abort),
			want:  event.EndAborted,
		},
		{
			// The run is cancelled before the batch's stop request.
			name: "Abort during a terminating tool batch",
			opts: Options{
				Provider: llmtest.NewScripted(llmtest.ToolCalls(echoCall)),
				Tools:    []Tool{slowEcho{namedTool{name: "echo"}}},
				Hooks: Hooks{AfterToolCall: func(context.Context, AfterToolCallInput) (AfterToolCallResult, error) {
					return AfterToolCallResult{Terminate: true}, nil
				}},
			},
			react: on[event.ToolStart](abort),
			want:  event.EndAborted,
		},
		{
			name:  "Close while parked",
			opts:  Options{Provider: llmtest.NewScripted(llmtest.Done())},
			react: on[event.AgentParked](func(a *Agent, _ context.CancelFunc) { a.Close() }),
			want:  event.EndAborted,
		},
		{
			name:  "Abort while parked",
			opts:  Options{Provider: llmtest.NewScripted(llmtest.Done())},
			react: on[event.AgentParked](abort),
			want:  event.EndAborted,
		},
		{
			name:  "caller ctx cancelled while parked",
			opts:  Options{Provider: llmtest.NewScripted(llmtest.Done())},
			react: on[event.AgentParked](cancelCaller),
			want:  event.EndAborted,
		},
		{
			name:  "Abort mid-turn",
			opts:  Options{Provider: llmtest.Blocking()},
			react: on[event.MessageStart](abort),
			want:  event.EndAborted,
		},
		{
			// The hook's own error is a consequence of the abort.
			name: "hook fails after Abort",
			opts: Options{
				Provider: llmtest.NewScripted(llmtest.Done()),
				Hooks: Hooks{TransformContext: func(ctx context.Context, _ []llm.Message) ([]llm.Message, error) {
					<-ctx.Done()
					return nil, failing
				}},
			},
			react: on[event.AgentStart](abort),
			want:  event.EndAborted,
		},
		{
			name:      "provider fails",
			opts:      Options{Provider: llmtest.Failing(failing)},
			want:      event.EndError,
			wantError: true,
		},
		{
			// A provider's own timeout ends the run as failed.
			name:      "provider times out on its own",
			opts:      Options{Provider: llmtest.Failing(context.DeadlineExceeded)},
			want:      event.EndError,
			wantError: true,
		},
		{
			name: "hook fails",
			opts: Options{
				Provider: llmtest.NewScripted(llmtest.Done()),
				Hooks: Hooks{TransformContext: func(context.Context, []llm.Message) ([]llm.Message, error) {
					return nil, failing
				}},
			},
			want:      event.EndError,
			wantError: true,
		},
		{
			// AgentEnd carries a reason though the loop never returns.
			name: "hook exits the goroutine",
			opts: Options{
				Provider: llmtest.NewScripted(llmtest.Done()),
				Hooks: Hooks{TransformContext: func(context.Context, []llm.Message) ([]llm.Message, error) {
					runtime.Goexit()
					return nil, nil
				}},
			},
			want:      event.EndError,
			wantError: true,
		},
		{
			name: "turn cap reached",
			opts: Options{Provider: llmtest.NewScripted(llmtest.ToolCalls(echoCall)), MaxTurns: 1},
			want: event.EndMaxTurns,
		},
		{
			name: "tool batch terminates",
			opts: Options{
				Provider: llmtest.NewScripted(llmtest.ToolCalls(echoCall)),
				Hooks: Hooks{AfterToolCall: func(context.Context, AfterToolCallInput) (AfterToolCallResult, error) {
					return AfterToolCallResult{Terminate: true}, nil
				}},
			},
			want: event.EndTerminated,
		},
		{
			name:      "truncated without a hook",
			opts:      Options{Provider: llmtest.NewScripted([]llm.StreamEvent{{Done: true, Truncated: true}})},
			want:      event.EndTruncated,
			wantError: true,
		},
		{
			name: "truncated, hook declines retry",
			opts: Options{
				Provider: llmtest.NewScripted([]llm.StreamEvent{{Done: true, Truncated: true}}),
				Hooks: Hooks{OnTruncated: func(context.Context, TruncationInput) (TruncationResult, error) {
					return TruncationResult{}, nil
				}},
			},
			want: event.EndTruncated,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			end, before := runToEnd(t, tc.opts, question, tc.react)
			if end.Reason != tc.want {
				t.Errorf("AgentEnd.Reason = %q; want %q", end.Reason, tc.want)
			}
			if got := countEvents[event.Error](before) > 0; got != tc.wantError {
				t.Errorf("Error event emitted = %v; want %v", got, tc.wantError)
			}
		})
	}
}

// TestAgentEnd_Usage checks run usage sums every turn's usage.
func TestAgentEnd_Usage(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(
		[]llm.StreamEvent{{Done: true, ToolCalls: []llm.ToolCall{echoCall}, Usage: &llm.Usage{
			PromptTokens: 10, CompletionTokens: 2, CachedTokens: 1, CacheWriteTokens: 4,
		}}},
		llmtest.Done(), // a turn whose provider reports no usage still counts
		llmtest.TextUsage(&llm.Usage{PromptTokens: 20, CompletionTokens: 3}, "done"),
	)
	// Steering keeps the run going past the usage-less second turn.
	steered := false
	hooks := Hooks{SteeringMessages: func(context.Context) ([]llm.Message, error) {
		if steered {
			return nil, nil
		}
		steered = true
		return []llm.Message{{Role: "user", Content: "continue"}}, nil
	}}

	end, _ := runToEnd(t, Options{Provider: provider, Hooks: hooks, OneShot: true}, question, nil)

	want := event.RunUsage{
		Turns: 3, ToolCalls: 1,
		PromptTokens: 30, CompletionTokens: 5, CachedTokens: 1, CacheWriteTokens: 4,
	}
	if end.Usage != want {
		t.Errorf("AgentEnd.Usage = %+v; want %+v", end.Usage, want)
	}
}

// TestAgentEnd_FinalText checks FinalText holds text since the last reply.
func TestAgentEnd_FinalText(t *testing.T) {
	t.Parallel()

	narrate := []llm.StreamEvent{{Token: "Looking."}, {Done: true, ToolCalls: []llm.ToolCall{echoCall}}}
	tests := []struct {
		name  string
		opts  Options
		seed  []llm.Message
		react reaction
		want  string
	}{
		{
			name: "answer supersedes narration",
			opts: Options{Provider: llmtest.NewScripted(narrate, llmtest.Text("The ", "answer.")), OneShot: true},
			seed: question,
			want: "The answer.",
		},
		{
			name: "empty last turn keeps the narration",
			opts: Options{Provider: llmtest.NewScripted(narrate, llmtest.Done()), OneShot: true},
			seed: question,
			want: "Looking.",
		},
		{
			name: "text of a turn that failed mid-stream is kept",
			opts: Options{Provider: llmtest.NewScripted([]llm.StreamEvent{{Token: "partial"}, {Err: errors.New("boom")}})},
			seed: question,
			want: "partial",
		},
		{
			name:  "text of a turn aborted mid-stream is kept",
			opts:  Options{Provider: llmtest.Blocking("partial")},
			seed:  question,
			react: on[event.MessageUpdate](func(a *Agent, _ context.CancelFunc) { a.Abort() }),
			want:  "partial",
		},
		{
			// The second turn fails before writing anything.
			name: "earlier text survives a turn that broke off empty",
			opts: Options{Provider: llmtest.NewScripted(narrate)},
			seed: question,
			want: "Looking.",
		},
		{
			name: "seeded history is not this run's text",
			opts: Options{Provider: llmtest.Failing(errors.New("boom"))},
			seed: []llm.Message{{Role: "user", Content: "q"}, {Role: "assistant", Content: "old answer"}},
			want: "",
		},
		{
			// The run fails after the reply, before new text.
			name: "a reply starts a new exchange",
			opts: Options{Provider: llmtest.NewScripted(llmtest.Text("first"))},
			seed: question,
			react: on[event.AgentParked](func(a *Agent, _ context.CancelFunc) {
				a.Reply(context.Background(), "more")
			}),
			want: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			end, _ := runToEnd(t, tc.opts, tc.seed, tc.react)
			if end.FinalText != tc.want {
				t.Errorf("AgentEnd.FinalText = %q; want %q", end.FinalText, tc.want)
			}
		})
	}
}
