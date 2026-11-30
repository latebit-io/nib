package headless

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/latebit-io/nib/kit/event"
)

// scripted is an [Agent] whose Prompt plays a script onto the events
// channel. A script sends without a select, which is safe only below
// the channel's buffer.
type scripted struct {
	script    func()
	refuse    error
	cancelled atomic.Bool
}

func (s *scripted) Prompt(context.Context, string) error {
	if s.refuse != nil {
		return s.refuse
	}
	go s.script()
	return nil
}

func (s *scripted) Cancel() { s.cancelled.Store(true) }

// TestRunner_Run: each way a single run ends, and what the result says.
func TestRunner_Run(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		refuse error
		// script plays the run; cancel ends the caller's context.
		script      func(events chan<- event.Event, cancel context.CancelFunc)
		wantSuccess bool
		wantSummary string
		// wantError is a part of the one error expected, or "" for none.
		wantError  string
		wantCancel bool
	}{
		{
			name: "done",
			script: func(events chan<- event.Event, _ context.CancelFunc) {
				events <- event.AgentToken{Text: "I'll read "}
				events <- event.AgentToken{Text: "the file."}
				events <- event.AgentToolCall{Name: "read_file"}
				events <- event.AgentToolCall{Name: "glob"}
				events <- event.AgentToken{Text: "Done."}
				events <- event.AgentToolCall{Name: "read_file"}
				events <- event.AgentDone{Success: true}
			},
			// Turns are apart by one line; a trailing tool call adds none.
			wantSuccess: true, wantSummary: "I'll read the file.\nDone.",
		},
		{
			name:      "the agent refuses the prompt",
			refuse:    errors.New("a run is active"),
			wantError: "a run is active",
		},
		{
			name: "yields for a reply",
			script: func(events chan<- event.Event, _ context.CancelFunc) {
				events <- event.AgentToken{Text: "answer"}
				events <- event.AgentWaiting{}
			},
			wantSuccess: true, wantSummary: "answer", wantCancel: true,
		},
		{
			name: "yields after an error",
			script: func(events chan<- event.Event, _ context.CancelFunc) {
				events <- event.AgentToken{Text: "partial"}
				events <- event.AgentError{Err: "boom"}
				events <- event.AgentWaiting{}
			},
			wantSummary: "partial", wantError: "boom", wantCancel: true,
		},
		{
			name: "done without success",
			script: func(events chan<- event.Event, _ context.CancelFunc) {
				events <- event.AgentError{Err: "boom"}
				events <- event.AgentDone{}
			},
			wantError: "boom",
		},
		{
			name: "done without success or an error",
			script: func(events chan<- event.Event, _ context.CancelFunc) {
				events <- event.AgentToken{Text: "cut o"}
				events <- event.AgentDone{Reason: event.EndTruncated}
			},
			wantSummary: "cut o", wantError: "truncated",
		},
		{
			name:       "the caller cancels",
			script:     func(_ chan<- event.Event, cancel context.CancelFunc) { cancel() },
			wantError:  "canceled",
			wantCancel: true,
		},
		{
			name: "events end with no AgentDone",
			script: func(events chan<- event.Event, _ context.CancelFunc) {
				events <- event.AgentToken{Text: "partial"}
				close(events)
			},
			wantSummary: "partial",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events := make(chan event.Event, 16)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			agent := &scripted{refuse: tc.refuse, script: func() { tc.script(events, cancel) }}

			got := New(agent, events).Run(ctx, "go")

			if got.Success != tc.wantSuccess || got.Summary != tc.wantSummary {
				t.Errorf("result = %+v; want success %v, summary %q", got, tc.wantSuccess, tc.wantSummary)
			}
			switch {
			case tc.wantError == "" && len(got.Errors) != 0:
				t.Errorf("errors = %v; want none", got.Errors)
			case tc.wantError != "" && (len(got.Errors) != 1 || !strings.Contains(got.Errors[0], tc.wantError)):
				t.Errorf("errors = %v; want one with %q", got.Errors, tc.wantError)
			}
			if agent.cancelled.Load() != tc.wantCancel {
				t.Errorf("agent cancelled = %v; want %v", agent.cancelled.Load(), tc.wantCancel)
			}
		})
	}
}

// TestAppendSummary: past the cap the marker is written once and the
// rest is dropped.
func TestAppendSummary(t *testing.T) {
	t.Parallel()
	var summary strings.Builder
	truncated := appendSummary(&summary, strings.Repeat("x", maxSummaryBytes), false)
	if truncated {
		t.Fatal("text up to the cap was cut")
	}
	for range 2 {
		truncated = appendSummary(&summary, "more", truncated)
	}
	got := summary.String()
	if !truncated || strings.Count(got, "[summary truncated]") != 1 || strings.Contains(got, "more") {
		t.Errorf("truncated = %v, tail = %q; want one marker and nothing after the cap", truncated, got[maxSummaryBytes:])
	}
}

func TestResult_WriteJSON(t *testing.T) {
	t.Parallel()
	r := &Result{Success: true, Summary: "done"}
	var buf bytes.Buffer
	if err := r.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	var decoded Result
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if !decoded.Success || decoded.Summary != "done" {
		t.Errorf("decoded = %+v, want Success=true Summary=done", decoded)
	}
}
