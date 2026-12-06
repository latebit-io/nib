// Package headless drives one agent run without a frontend.
package headless

import (
	"cmp"
	"context"
	"log/slog"
	"strings"

	"github.com/latebit-io/nib/kit/event"
)

// Agent is what a [Runner] needs: start and stop.
type Agent interface {
	// Prompt starts a run; an error means none started.
	Prompt(ctx context.Context, prompt string) error
	// Cancel stops the active run.
	Cancel()
}

// Result is the outcome of one [Runner.Run].
type Result struct {
	// Success: the run ended well, or yielded without error.
	Success bool `json:"success"`
	// Summary is the text the agent streamed.
	Summary string `json:"summary"`
	// Errors are the run's errors, in order.
	Errors []string `json:"errors,omitempty"`
}

// Runner drains an agent's events through one run.
type Runner struct {
	agent  Agent
	events <-chan event.Event
}

// New returns a [Runner] for agent that reads events.
func New(agent Agent, events <-chan event.Event) *Runner {
	return &Runner{agent: agent, events: events}
}

// maxSummaryBytes bounds the summary kept, against a runaway transcript.
const maxSummaryBytes = 10 * 1024 * 1024

// Run starts the agent on prompt and drains events.
func (r *Runner) Run(ctx context.Context, prompt string) *Result {
	result := &Result{}
	if err := r.agent.Prompt(ctx, prompt); err != nil {
		result.Errors = []string{err.Error()}
		return result
	}
	var summary strings.Builder
	truncated, afterTool := false, false
	// Every return path keeps what was streamed.
	defer func() { result.Summary = summary.String() }()
	for {
		select {
		case <-ctx.Done():
			r.agent.Cancel()
			result.Errors = append(result.Errors, ctx.Err().Error())
			return result
		case ev, ok := <-r.events:
			if !ok {
				// Closed with no AgentDone: Success stays false.
				return result
			}
			switch e := ev.(type) {
			case event.AgentToken:
				// Text after a tool call starts its own line.
				if afterTool && summary.Len() > 0 && !strings.HasSuffix(summary.String(), "\n") {
					truncated = appendSummary(&summary, "\n", truncated)
				}
				afterTool = false
				truncated = appendSummary(&summary, e.Text, truncated)
			case event.AgentToolCall:
				afterTool = true
				slog.Debug("tool call", "name", e.Name)
			case event.AgentError:
				result.Errors = append(result.Errors, e.Err)
			case event.AgentWaiting:
				// A yield for a reply ends the single run.
				r.agent.Cancel()
				result.Success = len(result.Errors) == 0
				return result
			case event.AgentDone:
				result.Success = e.Success
				// A failure without an error records its end cause.
				if !e.Success && len(result.Errors) == 0 {
					result.Errors = append(result.Errors, endCause(e))
				}
				return result
			}
		}
	}
}

// endCause returns a failed run's error, else its reason.
func endCause(e event.AgentDone) string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "the run ended: " + cmp.Or(string(e.Reason), "failed")
}

// appendSummary adds text, reporting whether the cap is reached.
func appendSummary(summary *strings.Builder, text string, truncated bool) bool {
	if truncated {
		return true
	}
	if summary.Len()+len(text) > maxSummaryBytes {
		summary.WriteString("\n…[summary truncated]")
		return true
	}
	summary.WriteString(text)
	return false
}
