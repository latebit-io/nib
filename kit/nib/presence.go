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
// waits on the person. Nil stays nil: nobody is asked. The status names
// the server, never its text: reporters may pass it where others see it.
func watchForms(ask elicit.Asker, tracker *presence.Tracker) elicit.Asker {
	if ask == nil {
		return nil
	}
	return func(ctx context.Context, r elicit.Request) (elicit.Result, error) {
		defer tracker.Ask(presence.Input, termsafe.Line(brand.Name+" needs your input for "+r.From, maxWait))()
		return ask(ctx, r)
	}
}

// notifier runs the plugins' Notification hooks for each question put to
// the person, with Claude Code's notification types.
type notifier func(ctx context.Context, kind, message string)

// Asked implements [presence.AskReporter].
func (n notifier) Asked(ctx context.Context, s presence.Status) error {
	kind := hookspec.PermissionPrompt
	if s.Question == presence.Input {
		kind = hookspec.ElicitationDialog
	}
	n(ctx, kind, s.Message)
	return nil
}

// Report implements [presence.Reporter]: hooks hear of questions only.
func (notifier) Report(context.Context, presence.Status) error { return nil }

// Release implements [presence.Reporter]: SessionEnd hooks mark the end.
func (notifier) Release() error { return nil }
