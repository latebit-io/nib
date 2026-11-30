package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/latebit-io/nib/ai/llmtest"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/event"
	"github.com/latebit-io/nib/kit/headless"
	"github.com/latebit-io/nib/kit/tools/bash"
)

// TestKitWiring_ToolCallAndPark: a tool registered through [kit.New] is
// called by a scripted provider that then answers; the run parks and
// the summary is the final text.
func TestKitWiring_ToolCallAndPark(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	provider := llmtest.NewScripted(
		// Turn 1: a tool call.
		llmtest.ToolCalls(llmtest.Call("tc-1", "bash", `{"command":"echo findings"}`)),
		// Turn 2: final text. With no tool calls the agent waits, and the
		// Runner cancels and exits with Success=true.
		llmtest.Text("wrote findings"),
	)

	ag, err := kit.New(kit.Config{
		Provider:     provider,
		SystemPrompt: systemPrompt,
		Toolset: kit.Toolset{
			Tools: []kit.Tool{bash.New(root)},
		},
	})
	if err != nil {
		t.Fatalf("kit.New: %v", err)
	}
	sub, err := ag.Subscribe(kit.SubscribeOptions{BufferSize: eventBufferSize})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	events := sub.Events()
	defer closeAgent(ag, events)

	// Bound the run so a wedged translator/provider cannot hang CI.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	runner := headless.New(ag, events)
	result := runner.Run(ctx, "say what you found")

	if !result.Success {
		t.Fatalf("Success=false; runner did not park cleanly. errors=%v", result.Errors)
	}
	if len(result.Errors) != 0 {
		t.Fatalf("unexpected errors: %v", result.Errors)
	}
	if !strings.Contains(result.Summary, "wrote findings") {
		t.Errorf("summary missing final answer: %q", result.Summary)
	}
}

// TestKitWiring_AgentTokenBeforeAgentWaiting is the regression test
// for the AgentParked race: with the old hook-based AgentWaiting send,
// final-turn tokens could arrive on the consumer channel AFTER
// AgentWaiting because two writers raced (translator + hook). Now
// AgentWaiting flows through the translator alongside AgentToken,
// guaranteeing stream order. This test asserts the contract directly
// by inspecting raw event arrival order, not Runner-derived state.
func TestKitWiring_AgentTokenBeforeAgentWaiting(t *testing.T) {
	t.Parallel()

	provider := llmtest.NewScripted(llmtest.Text("first", " second", " third"))

	ag, err := kit.New(kit.Config{
		Provider:     provider,
		SystemPrompt: "test",
	})
	if err != nil {
		t.Fatalf("kit.New: %v", err)
	}
	sub, err := ag.Subscribe(kit.SubscribeOptions{BufferSize: eventBufferSize})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	events := sub.Events()
	defer closeAgent(ag, events)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	if err := ag.Prompt(ctx, "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	var sawTokens []string
	deadline := time.After(5 * time.Second)
drain:
	for {
		select {
		case ev := <-events:
			switch e := ev.(type) {
			case event.AgentToken:
				sawTokens = append(sawTokens, e.Text)
			case event.AgentWaiting:
				if len(sawTokens) != 3 {
					t.Errorf("AgentWaiting arrived after %d tokens, want 3 (race regression)", len(sawTokens))
				}
				ag.Cancel()
				break drain
			}
		case <-deadline:
			t.Fatalf("timeout waiting for AgentWaiting; saw tokens=%v", sawTokens)
		}
	}
}

// TestMessageFrom: "-" takes the message from stdin, within the cap,
// and anything else is the message itself.
func TestMessageFrom(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, message, stdin, want string
		refused                    bool
	}{
		{name: "given", message: "fix lint", stdin: "ignored", want: "fix lint"},
		{name: "stdin", message: "-", stdin: "  fix lint\n", want: "fix lint"},
		{name: "empty stdin", message: "-", stdin: " \n", refused: true},
		{name: "over the cap", message: "-", stdin: strings.Repeat("x", maxMessageSize+1), refused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := messageFrom(tc.message, strings.NewReader(tc.stdin))
			_, setup := errors.AsType[setupError](err)
			if got != tc.want || (err != nil) != tc.refused || setup != tc.refused {
				t.Errorf("messageFrom = %q, %v; want %q, refused as a setup error: %v", got, err, tc.want, tc.refused)
			}
		})
	}
}

// TestValidate: --output takes text or json, and only with -m; approve
// mode needs a session, and printing past sessions does not check it.
func TestValidate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		cfg config
		ok  bool
	}{
		{config{}, true},
		{config{message: "hi"}, true},
		{config{message: "hi", output: "json"}, true},
		{config{message: "hi", output: "text"}, true},
		{config{message: "hi", output: "yaml"}, false},
		{config{output: "json"}, false},
		{config{approve: true}, true},
		{config{approve: true, message: "do it"}, false},
		{config{approve: true, plugins: true}, false},
	}
	for _, tc := range cases {
		if err := tc.cfg.validate(); (err == nil) != tc.ok {
			t.Errorf("validate(%+v) = %v; want ok %v", tc.cfg, err, tc.ok)
		}
	}
}

// TestPrintResult: text is the summary alone; JSON is the whole result,
// a failed one included.
func TestPrintResult(t *testing.T) {
	t.Parallel()
	failed := &headless.Result{Summary: "half done", Errors: []string{"boom"}}
	var text, encoded strings.Builder
	if err := printResult(&text, failed, false); err != nil {
		t.Fatal(err)
	}
	if text.String() != "half done\n" {
		t.Errorf("text = %q; want the summary and a newline", text.String())
	}
	if err := printResult(&encoded, failed, true); err != nil {
		t.Fatal(err)
	}
	var got headless.Result
	if err := json.Unmarshal([]byte(encoded.String()), &got); err != nil {
		t.Fatalf("the JSON result does not parse: %v\n%s", err, encoded.String())
	}
	if got.Success || got.Summary != "half done" || len(got.Errors) != 1 || got.Errors[0] != "boom" {
		t.Errorf("JSON result = %+v; want the failed run as it was", got)
	}
	var ended strings.Builder
	if err := printResult(&ended, &headless.Result{Summary: "done\n\n"}, false); err != nil || ended.String() != "done\n" {
		t.Errorf("an answer ending in newlines printed %q, %v; want one newline", ended.String(), err)
	}
	var none strings.Builder
	if err := printResult(&none, &headless.Result{Success: true}, false); err != nil || none.Len() != 0 {
		t.Errorf("a run with no summary printed %q, %v; want nothing", none.String(), err)
	}
}
