package nib

import (
	"context"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/kit/elicit"
	"github.com/latebit-io/nib/kit/hookspec"
	"github.com/latebit-io/nib/kit/internal/termsafe"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/presence"
)

// maxWait bounds what a blocked status says, in runes.
const maxWait = 200

// watchQuestions marks the agent blocked while the gate's question, or
// a hook's put through it, waits on the person.
func watchQuestions(gate *permission.Gate, tracker *presence.Tracker) {
	gate.OnAsk(func(r permission.Request) func() {
		return tracker.Ask(presence.Permission, termsafe.Line(brand.Name+" needs your permission to use "+r.Tool, maxWait))
	})
}

// watchForms is ask, marking the agent blocked while a server's question
// waits on the person. Nil stays nil: nobody is asked.
func watchForms(ask elicit.Asker, tracker *presence.Tracker) elicit.Asker {
	if ask == nil {
		return nil
	}
	return func(ctx context.Context, r elicit.Request) (elicit.Result, error) {
		what := r.From
		if r.Message != "" {
			what += ": " + r.Message
		}
		defer tracker.Ask(presence.Input, termsafe.Line(what, maxWait))()
		return ask(ctx, r)
	}
}

// notifier runs the plugins' Notification hooks once for each question
// that blocks the agent, with Claude Code's notification types.
type notifier struct {
	notify func(ctx context.Context, kind, message string)
	last   uint64 // the newest question notified; calls come one at a time
}

// Report implements [presence.Reporter]. An older question reported again,
// once a newer one is answered, was notified already.
func (n *notifier) Report(ctx context.Context, s presence.Status) error {
	if s.State != presence.Blocked || s.Asked <= n.last {
		return nil
	}
	n.last = s.Asked
	kind := hookspec.PermissionPrompt
	if s.Question == presence.Input {
		kind = hookspec.ElicitationDialog
	}
	n.notify(ctx, kind, s.Message)
	return nil
}

// Release implements [presence.Reporter]: SessionEnd hooks mark the end.
func (*notifier) Release() error { return nil }
