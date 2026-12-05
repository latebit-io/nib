package permission

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
)

// answers is an asker that gives the next prepared decision and keeps
// what it was asked.
type answers struct {
	next []Decision
	seen []Request
}

func (a *answers) ask(_ context.Context, r Request) (Decision, error) {
	a.seen = append(a.seen, r)
	d := a.next[0]
	a.next = a.next[1:]
	return d, nil
}

func call(t *testing.T, g *Gate, id, tool, args string) kit.BeforeToolCallResult {
	t.Helper()
	res, err := g.Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: id, Name: tool, Args: args})
	if err != nil {
		t.Fatalf("%s %s: %v", tool, args, err)
	}
	return res
}

// tc is the tool call the agent would hand the tool.
func tc(id, tool, args string) llm.ToolCall {
	return llm.ToolCall{ID: id, Function: llm.FunctionCall{Name: tool, Arguments: args}}
}

// shell is a policy like a shell's: always-allow covers the exact command.
func shell(args string) Check {
	if args == "rm" {
		return Check{Detail: args, Reason: "destructive", Scope: args}
	}
	return Check{Detail: args, Scope: args}
}

// TestGate_Autonomous: nothing is asked and nothing is refused here;
// a tool keeps its own refusals, and no call counts as approved.
func TestGate_Autonomous(t *testing.T) {
	a := &answers{}
	g := New()
	g.SetAsker(a.ask)
	g.Register("bash", shell)
	if call(t, g, "1", "bash", "rm").Block || call(t, g, "2", "unknown", "{}").Block {
		t.Error("the autonomous mode must not refuse a call")
	}
	if len(a.seen) != 0 || g.Approved(tc("1", "bash", "rm")) {
		t.Errorf("asked %d times, or the call counted as approved; want neither", len(a.seen))
	}
}

// TestGate_Approve: every call is asked about unless its policy says it
// only reads; the answer decides; always-allow covers one scope.
func TestGate_Approve(t *testing.T) {
	a := &answers{next: []Decision{Allow, Deny, AllowAlways, Allow}}
	g := New()
	g.SetAsker(a.ask)
	g.Register("bash", shell)
	g.Register("read_file", Unasked)
	g.SetMode(Approve)

	if call(t, g, "1", "bash", "rm").Block || !g.Approved(tc("1", "bash", "rm")) || g.Approved(tc("1", "bash", "rm")) {
		t.Error("an allowed call must run and count as approved, once")
	}
	if res := call(t, g, "2", "bash", "make"); !res.Block || res.Reason != rejected || g.Approved(tc("2", "bash", "make")) {
		t.Errorf("denied call = %+v, want it refused and not approved", res)
	}
	if call(t, g, "3", "bash", "make").Block || call(t, g, "4", "bash", "make").Block || !g.Approved(tc("4", "bash", "make")) {
		t.Error("an always-allowed command must run, and run again unasked")
	}
	if call(t, g, "5", "read_file", `{"path":"a"}`).Block {
		t.Error("a tool that only reads must run unasked")
	}
	long := strings.Repeat("x", 500)
	if call(t, g, "6", "mcp__srv__do", long).Block {
		t.Error("the unknown tool was allowed and must run")
	}
	if len(a.seen) != 4 {
		t.Fatalf("asked %d times, want 4 (not for the repeat or the read)", len(a.seen))
	}
	if first := a.seen[0]; first.Tool != "bash" || first.Detail != "rm" || first.Reason != "destructive" {
		t.Errorf("request = %+v, want the tool, the detail and the reason", first)
	}
	if last := a.seen[3]; last.Tool != "mcp__srv__do" || len(last.Detail) > maxDetail+4 {
		t.Errorf("a tool with no policy must be asked about with a short view of its arguments: %+v", last)
	}
}

// TestGate_NobodyToAsk: without a frontend the approve mode refuses
// instead of waiting, and an asker's error ends the call.
func TestGate_NobodyToAsk(t *testing.T) {
	g := New()
	g.Register("bash", shell)
	g.SetMode(Approve)
	if res := call(t, g, "1", "bash", "make"); !res.Block || res.Reason != nobody {
		t.Errorf("with nobody to ask: %+v, want a refusal that says so", res)
	}
	g.SetAsker(func(context.Context, Request) (Decision, error) { return Deny, context.Canceled })
	if _, err := g.Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: "2", Name: "bash", Args: "make"}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the asker's error", err)
	}
}

// TestGate_ApprovalCoversOneCallOnly: an approval lifts a refusal for
// the call that was asked about, and for nothing else: not another tool
// or other arguments under the same ID, and not after the call ended.
func TestGate_ApprovalCoversOneCallOnly(t *testing.T) {
	a := &answers{next: []Decision{Allow, Allow, Allow}}
	g := New()
	g.SetAsker(a.ask)
	g.Register("bash", shell)
	g.SetMode(Approve)
	approve := func(id, tool, args string) {
		t.Helper()
		if call(t, g, id, tool, args).Block {
			t.Fatalf("the approved %s call must pass", tool)
		}
	}

	// The write never asks whether it was approved; its call then ends.
	// Probed exactly as approved, so only the cleanup can make it false.
	approve("1", "write_file", `{"path":"a"}`)
	if _, err := g.Hooks().AfterToolCall(context.Background(), kit.AfterToolCallInput{CallID: "1", Name: "write_file"}); err != nil {
		t.Fatal(err)
	}
	if g.Approved(tc("1", "write_file", `{"path":"a"}`)) {
		t.Error("an approval must end with its call, claimed or not")
	}

	// One approval per probe: a probe consumes the approval it checks.
	approve("2", "bash", "make")
	if g.Approved(tc("2", "bash", "rm")) {
		t.Error("an approval must not cover other arguments")
	}
	approve("3", "bash", "make")
	if g.Approved(tc("3", "write_file", "make")) {
		t.Error("an approval must not cover another tool")
	}
}

// TestGate_Overlay: an overlay's policies are its own; the mode, the
// person asked and what was allowed always are the session's.
func TestGate_Overlay(t *testing.T) {
	g := New()
	g.Register("read", func(string) Check { return Check{Skip: true} })
	a := &answers{next: []Decision{AllowAlways}}
	g.SetAsker(a.ask)
	o := g.Overlay()
	o.Register("write", func(string) Check { return Check{Preview: func() string { return "the diff" }} })
	g.SetMode(Approve)
	if o.Mode() != Approve {
		t.Error("a mode set on the session must reach the overlay")
	}
	if res := call(t, o, "1", "read", "{}"); res.Block || len(a.seen) != 0 {
		t.Errorf("the overlay lost the session's read policy: %+v, asked %d", res, len(a.seen))
	}
	if res := call(t, o, "2", "write", "{}"); res.Block || len(a.seen) != 1 || a.seen[0].Preview != "the diff" {
		t.Errorf("overlay write: %+v, asked %+v", res, a.seen)
	}
	if res := call(t, g, "3", "write", "{}"); res.Block || len(a.seen) != 1 {
		t.Errorf("an always given in the overlay must hold for the session: %+v, asked %d", res, len(a.seen))
	}
	if !g.Approved(tc("3", "write", "{}")) {
		t.Error("the session's approval of its call must be recorded")
	}
}

// TestGate_Ask: a question from outside the gate reaches the person in
// the autonomous mode too, and a session with nobody says so.
func TestGate_Ask(t *testing.T) {
	g := New()
	if _, asked, err := g.Ask(context.Background(), Request{Tool: "bash"}); asked || err != nil {
		t.Errorf("asked = %v, %v; want nobody to ask", asked, err)
	}
	var got Request
	g.SetAsker(func(_ context.Context, r Request) (Decision, error) {
		got = r
		return Allow, nil
	})
	decision, asked, err := g.Ask(context.Background(), Request{Tool: "bash", Args: `{"command":"ls"}`, Reason: "a hook asks"})
	if decision != Allow || !asked || err != nil {
		t.Errorf("Ask = %v, %v, %v; want the person's allow", decision, asked, err)
	}
	if got.Detail != `{"command":"ls"}` || got.Reason != "a hook asks" {
		t.Errorf("request = %+v; want the arguments as the detail and the reason kept", got)
	}
	// A tool the gate knows is shown as its own question would show it.
	g.Register("bash", func(string) Check {
		return Check{Detail: "rm x", Reason: "deletes files", Preview: func() string { return "- x" }}
	})
	if _, _, err := g.Ask(context.Background(), Request{Tool: "bash", Args: `{"command":"rm x"}`, Reason: "a hook asks"}); err != nil {
		t.Fatal(err)
	}
	if got.Detail != "rm x" || got.Reason != "a hook asks; deletes files" || got.Preview != "- x" {
		t.Errorf("request = %+v; want the command, both reasons and the preview", got)
	}
	// A yes is a grant for the call as it was asked about, and no other.
	call := llm.ToolCall{ID: "7", Function: llm.FunctionCall{Name: "bash", Arguments: `{"command":"rm x"}`}}
	if _, _, err := g.Ask(context.Background(), Request{Tool: "bash", CallID: "7", Args: `{"command":"rm x"}`}); err != nil {
		t.Fatal(err)
	}
	other := call
	other.Function.Arguments = `{"command":"rm y"}`
	if g.Approved(other) {
		t.Error("a yes to one command approved another")
	}
	if _, _, err := g.Ask(context.Background(), Request{Tool: "bash", CallID: "7", Args: `{"command":"rm x"}`}); err != nil || !g.Approved(call) {
		t.Errorf("the call the person said yes to is not approved (%v)", err)
	}
}

// TestGate_OnAsk: the watcher hears of each question while it waits,
// the gate's own and one put through Ask, and of nothing answered unasked.
func TestGate_OnAsk(t *testing.T) {
	g := New()
	g.SetMode(Approve)
	var log []string
	g.OnAsk(func(r Request) func() {
		log = append(log, "ask "+r.Tool)
		return func() { log = append(log, "answered "+r.Tool) }
	})
	g.SetAsker(func(_ context.Context, r Request) (Decision, error) {
		log = append(log, "asking "+r.Tool)
		return Allow, nil
	})
	call(t, g, "1", "bash", `{"command":"ls"}`)
	if _, _, err := g.Ask(context.Background(), Request{Tool: "edit"}); err != nil {
		t.Fatal(err)
	}
	g.Register("read", Unasked)
	call(t, g, "2", "read", `{}`)
	want := []string{"ask bash", "asking bash", "answered bash", "ask edit", "asking edit", "answered edit"}
	if !slices.Equal(log, want) {
		t.Errorf("log = %q; want %q", log, want)
	}
	// An overlay shares the session's watcher.
	log = nil
	call(t, g.Overlay(), "3", "bash", `{"command":"pwd"}`)
	if len(log) != 3 {
		t.Errorf("overlay log = %q; want the question watched", log)
	}
}
