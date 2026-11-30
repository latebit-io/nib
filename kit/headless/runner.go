// Package headless drives a kit agent through one run without a
// frontend: it starts the agent on a prompt, drains its events and
// reports the outcome as a [Result].
package headless

import (
	"cmp"
	"context"
	"log/slog"
	"strings"

	"github.com/latebit-io/nib/kit/event"
)

// Agent is what a [Runner] needs of an agent: to start it on a prompt
// and to stop it. A kit.Agent satisfies it.
type Agent interface {
	// Prompt starts a run on prompt; an error means it did not start.
	Prompt(ctx context.Context, prompt string) error
	// Cancel stops the active run. It is safe to call with none active.
	Cancel()
}

// Result is the outcome of one [Runner.Run].
type Result struct {
	// Success is true when the run ended well, or yielded for a reply
	// with no error seen.
	Success bool `json:"success"`
	// Summary is the text the agent streamed, up to a 10 MB cap.
	Summary string `json:"summary"`
	// Errors are the errors met during the run, in order; a cancelled
	// context's error is among them, and a run that ends failed has one.
	Errors []string `json:"errors,omitempty"`
}

// Runner drains an agent's events through one run. It is not for
// concurrent use.
type Runner struct {
	agent  Agent
	events <-chan event.Event
}

// New returns a [Runner] for agent, reading its events from events.
func New(agent Agent, events <-chan event.Event) *Runner {
	return &Runner{agent: agent, events: events}
}

// maxSummaryBytes bounds the summary kept, against a runaway transcript.
const maxSummaryBytes = 10 * 1024 * 1024

// Run starts the agent on prompt and drains events until the run ends,
// yields for a reply, or ctx is cancelled. A prompt the agent refuses
// is an error in the result.
func (r *Runner) Run(ctx context.Context, prompt string) *Result {
	result := &Result{}
	if err := r.agent.Prompt(ctx, prompt); err != nil {
		result.Errors = []string{err.Error()}
		return result
	}
	var summary strings.Builder
	truncated, afterTool := false, false
	// Every way out keeps what was streamed, a failed run's too.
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
				// Text after a tool call starts its own line, or two
				// turns' sentences run together.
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
				// A single run has nobody to reply: the yield is its end.
				r.agent.Cancel()
				result.Success = len(result.Errors) == 0
				return result
			case event.AgentDone:
				result.Success = e.Success
				// A run cut off at the output limit fails with no
				// AgentError: no failure goes unexplained.
				if !e.Success && len(result.Errors) == 0 {
					result.Errors = append(result.Errors, endCause(e))
				}
				return result
			}
		}
	}
}

// endCause says why a failed run ended: its error, else its reason.
func endCause(e event.AgentDone) string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "the run ended: " + cmp.Or(string(e.Reason), "failed")
}

// appendSummary adds text to the summary, and reports whether the cap
// has been reached: past it, a marker is written once and text dropped.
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
