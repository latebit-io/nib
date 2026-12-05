package nib

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmtest"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/elicit"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/hookspec"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/presence"
)

// reporter sends what it is told, one line per status, to told.
type reporter struct {
	told chan string
	mu   sync.Mutex
	log  []string // the lines await has read
}

func newReporter() *reporter { return &reporter{told: make(chan string, 64)} }

func (r *reporter) Report(_ context.Context, s presence.Status) error {
	r.told <- strings.TrimSpace(s.State.String() + " " + s.Message)
	return nil
}

func (r *reporter) Release() error {
	r.told <- "released"
	return nil
}

// await reads what the reporter was told up to want, and returns all it
// has read since it began.
func (r *reporter) await(want string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for line := range r.told {
		r.log = append(r.log, line)
		if line == want {
			break
		}
	}
	return slices.Clone(r.log)
}

// TestPresence_Run: an extension's reporter hears the agent blocked
// while the gate asks and while a server's question waits, done at the
// end, and released when the extension is switched off.
func TestPresence_Run(t *testing.T) {
	_, sub := project(t)
	r := newReporter()
	registry, err := extension.NewRegistry(extension.Spec{Name: "pane", Default: true, New: func(context.Context, extension.Env) (extension.Extension, error) {
		return extension.Extension{Reporter: r}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := Assemble(context.Background(), Options{Dir: sub, Extensions: registry, Toolset: kit.Toolset{Tools: []kit.Tool{named("host_tool")}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }() // nothing was started that can fail to stop

	const asked = "blocked nib needs your permission to use host_tool"
	a.Permission.SetMode(permission.Approve)
	a.Permission.SetAsker(func(context.Context, permission.Request) (permission.Decision, error) {
		r.await(asked)
		return permission.Allow, nil
	})
	provider := llmtest.NewScripted(llmtest.ToolCalls(llmtest.Call("c1", "host_tool", `{}`)), llmtest.Text("done"))
	ag, err := a.Agent(provider)
	if err != nil {
		t.Fatal(err)
	}
	defer ag.Close()
	// Told nothing until the session has an agent.
	r.await("idle")
	if _, err := ag.Run(context.Background(), []llm.Message{{Role: "user", Content: "use it"}}); err != nil {
		t.Fatal(err)
	}
	// Only the latest status is sent: the working between may be skipped.
	if log := r.await("done"); slices.Index(log, asked) < 1 {
		t.Errorf("told %q; want idle, blocked on the gate, then done", log)
	}

	// The server's own words stay with the asker.
	a.SetAsker(func(context.Context, elicit.Request) (elicit.Result, error) {
		r.await("blocked nib needs your input for docs")
		return elicit.Result{Action: elicit.Accept}, nil
	})
	if _, err := a.ask(context.Background(), elicit.Request{From: "docs", Message: "Your token, please"}); err != nil {
		t.Fatal(err)
	}
	r.await("done")

	if _, err := a.Switch(context.Background(), extension.Switches{Disable: []string{"pane"}}); err != nil {
		t.Fatal(err)
	}
	r.await("released")
}

// TestEndSession: the reporters are released before the SessionEnd
// hooks run, so no Notification hook runs after them.
func TestEndSession(t *testing.T) {
	_, sub := project(t)
	r := newReporter()
	registry, err := extension.NewRegistry(extension.Spec{Name: "pane", Default: true, New: func(context.Context, extension.Env) (extension.Extension, error) {
		return extension.Extension{Reporter: r}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := Assemble(context.Background(), Options{Dir: sub, Extensions: registry})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }() // nothing was started that can fail to stop
	ag, err := a.Agent(llmtest.NewScripted(llmtest.Text("done")))
	if err != nil {
		t.Fatal(err)
	}
	defer ag.Close()
	r.await("idle")
	a.EndSession(context.Background(), "other")
	select {
	case line := <-r.told:
		if line != "released" {
			t.Errorf("after EndSession, told %q; want released", line)
		}
	default:
		t.Error("EndSession returned before the reporter was released")
	}
}

// TestNotifier: each question runs the hooks with Claude Code's type for
// it; a status change runs nothing.
func TestNotifier(t *testing.T) {
	var kinds []string
	n := notifier(func(_ context.Context, kind, _ string) { kinds = append(kinds, kind) })
	ctx := context.Background()
	for _, s := range []presence.Status{
		{State: presence.Blocked, Question: presence.Permission, Asked: 1},
		{State: presence.Blocked, Question: presence.Input, Asked: 2},
	} {
		if err := n.Asked(ctx, s); err != nil {
			t.Fatal(err)
		}
		if err := n.Report(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{hookspec.PermissionPrompt, hookspec.ElicitationDialog}
	if !slices.Equal(kinds, want) {
		t.Errorf("notified %q; want %q", kinds, want)
	}
}
