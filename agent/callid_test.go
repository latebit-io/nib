package agent

import (
	"context"
	"slices"
	"testing"

	"github.com/latebit-io/nib/agent/event"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmtest"
)

// TestRepeatedCallIDs checks everyone sees the same, distinct call IDs.
func TestRepeatedCallIDs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		ids, want []string
	}{
		{"distinct stay", []string{"a", "b"}, []string{"a", "b"}},
		{"repeats", []string{"a", "a", "b", "a"}, []string{"a", "a_2", "b", "a_3"}},
		{"new name taken before", []string{"a_2", "a", "a"}, []string{"a_2", "a", "a_3"}},
		{"new name taken after", []string{"a", "a", "a_2"}, []string{"a", "a_2", "a_2_2"}},
		{"empty stay", []string{"", "a", ""}, []string{"", "a", ""}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var calls []llm.ToolCall
			for _, id := range tc.ids {
				calls = append(calls, llmtest.Call(id, "echo", "{}"))
			}
			provider := llmtest.NewScripted(llmtest.ToolCalls(calls...), llmtest.Text("ok"))
			seen := map[string][]string{}
			see := func(where, id string) { seen[where] = append(seen[where], id) }
			_, events := runToEnd(t, Options{
				Provider: provider,
				OneShot:  true,
				Tools: []Tool{funcTool{namedTool{name: "echo"}, func(_ context.Context, c llm.ToolCall) ToolResult {
					see("tool", c.ID)
					return ToolResult{Content: "ok"}
				}}},
				Hooks: Hooks{
					BeforeToolCall: func(_ context.Context, c BeforeToolCallInput) (BeforeToolCallResult, error) {
						see("before hook", c.CallID)
						return BeforeToolCallResult{}, nil
					},
					AfterToolCall: func(_ context.Context, c AfterToolCallInput) (AfterToolCallResult, error) {
						see("after hook", c.CallID)
						return AfterToolCallResult{}, nil
					},
				},
			}, question, nil)

			for _, ev := range events {
				switch e := ev.(type) {
				case event.MessageEnd:
					for _, c := range e.Message.ToolCalls {
						see("message", c.ID)
					}
				case event.ToolStart:
					see("start", e.CallID)
				case event.ToolEnd:
					see("end", e.CallID)
				}
			}
			for _, m := range provider.Requests()[1].Messages {
				for _, c := range m.ToolCalls {
					see("sent calls", c.ID)
				}
				if m.Role == "tool" {
					see("sent results", m.ToolCallID)
				}
			}
			for _, where := range []string{"tool", "before hook", "after hook", "message", "start", "end", "sent calls", "sent results"} {
				if !slices.Equal(seen[where], tc.want) {
					t.Errorf("%s: IDs %q; want %q", where, seen[where], tc.want)
				}
			}
			for i, c := range calls {
				if c.ID != tc.ids[i] {
					t.Errorf("the provider's call %d became %q; want %q", i, c.ID, tc.ids[i])
				}
			}
		})
	}
}

// TestRepeatedCallIDs_CutShort checks an unrun repeat still gets its result.
func TestRepeatedCallIDs_CutShort(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, err := New(Options{
		Provider: llmtest.NewScripted(llmtest.ToolCalls(llmtest.Call("a", "echo", "{}"), llmtest.Call("a", "echo", "{}"))),
		Events:   make(chan event.Event, 64),
		OneShot:  true,
		Tools: []Tool{funcTool{namedTool{name: "echo"}, func(context.Context, llm.ToolCall) ToolResult {
			cancel()
			return ToolResult{Content: "ok"}
		}}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.PromptWithMessages(ctx, question); err != nil {
		t.Fatalf("PromptWithMessages: %v", err)
	}
	a.WaitForIdle()

	var got []string
	for _, m := range a.State().Messages {
		if m.Role == "tool" {
			got = append(got, m.ToolCallID+": "+m.Content)
		}
	}
	if want := []string{"a: ok", "a_2: " + unfinishedToolResult}; !slices.Equal(got, want) {
		t.Errorf("results %q; want %q", got, want)
	}
}
