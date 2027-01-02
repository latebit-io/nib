package kit

import (
	agentevent "github.com/latebit-io/nib/agent/event"
	"github.com/latebit-io/nib/kit/event"
)

// flushMark is [Agent.Flush]'s place among the events.
type flushMark struct {
	agentevent.Event // nil: makes the mark an event
	reached          chan struct{}
}

// translateEvents republishes foundation events as kit events on [Agent.bus].
func (a *Agent) translateEvents() {
	// Closed on exit; Close waits for it.
	defer close(a.translatorDone)
	for {
		select {
		case ev := <-a.foundationEvents:
			a.translate(ev)
		case <-a.done:
			for {
				select {
				case ev := <-a.foundationEvents:
					a.translate(ev)
				default:
					return
				}
			}
		}
	}
}

// translate maps one foundation event to its kit equivalent.
func (a *Agent) translate(ev agentevent.Event) {
	switch e := ev.(type) {
	case flushMark:
		close(e.reached)
	case agentevent.TurnStart:
		a.bus.Publish(event.AgentTurnStart{})
	case agentevent.MessageUpdate:
		a.bus.Publish(event.AgentToken{Text: e.Delta})
	case agentevent.ThinkingUpdate:
		a.bus.Publish(event.AgentThought{Text: e.Delta})
	case agentevent.TurnUsage:
		a.bus.Publish(event.AgentTurnUsage{
			Turn:             e.Turn,
			PromptTokens:     e.PromptTokens,
			CompletionTokens: e.CompletionTokens,
			CachedTokens:     e.CachedTokens,
			ToolCalls:        e.ToolCalls,
		})
	case agentevent.ToolStart:
		a.bus.Publish(event.AgentToolCall{Name: e.Name, Args: e.Args, CallID: e.CallID})
	case agentevent.ToolEnd:
		a.bus.Publish(event.AgentToolResult{CallID: e.CallID, Name: e.Name, Args: e.Args, IsError: e.IsError, Output: e.Result})
	case agentevent.Error:
		a.bus.Publish(event.AgentError{Err: e.Err})
	case agentevent.AgentParked:
		a.bus.Publish(event.AgentWaiting{Finished: e.Finished})
	case agentevent.MaxTurnsReached:
		a.bus.Publish(event.AgentMaxTurns{Turns: e.Turns})
	case agentevent.AgentEnd:
		a.bus.Publish(doneFrom(e))
	}
}

// doneFrom translates the run-end record; the reason decides Success.
func doneFrom(e agentevent.AgentEnd) event.AgentDone {
	reason := event.EndReason(e.Reason)
	return event.AgentDone{
		Success:   reason == event.EndCompleted || reason == event.EndMaxTurns || reason == event.EndTerminated,
		Reason:    reason,
		Usage:     event.RunUsage(e.Usage),
		FinalText: e.FinalText,
		Err:       e.Err,
	}
}
