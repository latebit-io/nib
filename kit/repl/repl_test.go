package repl

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmtest"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/command"
	"github.com/latebit-io/nib/kit/elicit"
	"github.com/latebit-io/nib/kit/event"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/tools/todo"
)

// screen holds the session's output; safe for concurrent reads.
type screen struct {
	grew chan struct{} // holds one token after new output
	mu   sync.Mutex
	buf  strings.Builder
}

func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case s.grew <- struct{}{}:
	default:
	}
	return s.buf.Write(p)
}

func (s *screen) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// harness runs a session the test types into.
type harness struct {
	t         *testing.T
	repl      *REPL
	out       *screen
	keys      *io.PipeWriter
	interrupt chan os.Signal
	cancel    context.CancelFunc // ends Run's context
	done      chan error
}

// build is an agent closed with the test.
func build(t *testing.T, cfg kit.Config) *kit.Agent {
	t.Helper()
	ag, err := kit.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ag.Close)
	return ag
}

func newAgent(t *testing.T, provider llm.Provider, system string) *kit.Agent {
	t.Helper()
	return build(t, kit.Config{Provider: provider, SystemPrompt: system})
}

// start runs a session on agent, calling setup first.
func start(t *testing.T, agent *kit.Agent, system string, setup func(*REPL, *command.Registry)) *harness {
	t.Helper()
	in, keys := io.Pipe()
	h := &harness{t: t, out: &screen{grew: make(chan struct{}, 1)}, keys: keys, interrupt: make(chan os.Signal, 1), done: make(chan error, 1)}
	reg := command.NewRegistry()
	r, err := New(Options{Agent: agent, SystemPrompt: system, In: in, Out: h.out, Commands: reg, Interrupt: h.interrupt})
	if err != nil {
		t.Fatal(err)
	}
	h.repl = r
	for _, c := range append(Commands(r), command.NewHelp(reg)) {
		if err := reg.Register(c); err != nil {
			t.Fatal(err)
		}
	}
	if setup != nil {
		setup(r, reg)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- r.Run(ctx) }()
	t.Cleanup(cancel)
	t.Cleanup(func() { _ = keys.Close() }) // closing ends the loop; error dropped
	return h
}

// typeLine sends one line, as the person would.
func (h *harness) typeLine(line string) {
	h.t.Helper()
	if _, err := io.WriteString(h.keys, line+"\n"); err != nil {
		h.t.Fatalf("type %q: %v", line, err)
	}
}

// see waits until the output contains want.
func (h *harness) see(want string) {
	h.t.Helper()
	h.seeTimes(want, 1)
}

// seeTimes waits until the output contains want n times.
func (h *harness) seeTimes(want string, n int) {
	h.t.Helper()
	h.until(want, func(out string) bool { return strings.Count(out, want) >= n })
}

// until waits for output that passes ok; want names it.
func (h *harness) until(want string, ok func(out string) bool) {
	h.t.Helper()
	deadline := time.After(5 * time.Second)
	for !ok(h.out.String()) {
		select {
		case <-h.out.grew:
		case <-deadline:
			h.t.Fatalf("output never showed %q:\n%s", want, h.out.String())
		}
	}
}

// ended waits for Run to return.
func (h *harness) ended() {
	h.t.Helper()
	select {
	case err := <-h.done:
		if err != nil {
			h.t.Errorf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		h.t.Fatalf("the session did not end:\n%s", h.out.String())
	}
}

// finish ends the input and waits for Run to return.
func (h *harness) finish() {
	h.t.Helper()
	if err := h.keys.Close(); err != nil {
		h.t.Fatal(err)
	}
	h.ended()
}

// contents returns the role and text of each message.
func contents(msgs []llm.Message) string {
	parts := make([]string, 0, len(msgs))
	for _, m := range msgs {
		parts = append(parts, m.Role+":"+m.Content)
	}
	return strings.Join(parts, " | ")
}

// TestRun_ConversationContinues checks later requests carry the earlier exchange.
func TestRun_ConversationContinues(t *testing.T) {
	provider := llmtest.NewScripted(llmtest.Text("hel", "lo"), llmtest.Text("again"))
	h := start(t, newAgent(t, provider, "sys"), "sys", nil)

	h.typeLine("hi")
	h.see("hello\n> ")
	h.typeLine("more")
	h.see("again\n> ")
	h.finish()

	reqs := provider.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	if got, want := contents(reqs[1].Messages), "system:sys | user:hi | assistant:hello | user:more"; got != want {
		t.Errorf("second request = %s\nwant %s", got, want)
	}
}

// TestRun_InterruptStopsTheRun checks Ctrl-C stops a run, else the session.
func TestRun_InterruptStopsTheRun(t *testing.T) {
	h := start(t, newAgent(t, llmtest.Blocking("thinking"), ""), "", nil)

	h.typeLine("go")
	h.see("thinking")
	h.interrupt <- os.Interrupt
	h.see("(stopped)\n> ")
	h.interrupt <- os.Interrupt
	h.ended()
}

// TestRun_EndOfInputLetsTheRunFinish checks the answer prints after input ends.
func TestRun_EndOfInputLetsTheRunFinish(t *testing.T) {
	provider := llmtest.NewScripted(llmtest.Text("the answer"))
	h := start(t, newAgent(t, provider, ""), "", nil)
	h.typeLine("question")
	h.finish()
	if !strings.Contains(h.out.String(), "the answer") {
		t.Errorf("the answer was not printed:\n%s", h.out.String())
	}
}

func TestRun_Commands(t *testing.T) {
	provider := llmtest.NewScripted(llmtest.Text("one"), llmtest.Text("two"))
	h := start(t, newAgent(t, provider, "sys"), "sys", nil)

	h.typeLine("/help")
	h.see("/clear")
	h.typeLine("/nope")
	h.see("error:")
	h.typeLine("first")
	h.see("one\n> ")
	h.typeLine("/clear")
	h.see("(stopped)\n> ")
	h.typeLine("second")
	h.see("two\n> ")
	h.typeLine("/quit")
	h.ended()

	reqs := provider.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2: a command must not reach the model", len(reqs))
	}
	if got, want := contents(reqs[1].Messages), "system:sys | user:second"; got != want {
		t.Errorf("after /clear the request = %s\nwant %s", got, want)
	}
}

// swap is a test command that replaces the session's agent.
type swap struct {
	repl *REPL
	next *kit.Agent
}

func (swap) Definition() command.Definition {
	return command.Definition{Name: "swap", Description: "Swap the agent.", Source: command.Source{Kind: command.SourceBuiltin}}
}

func (s swap) Handle(context.Context, command.Session, string) error {
	return s.repl.Swap(s.next, "new sys")
}

// TestSwap_KeepsTheConversation checks the new agent gets earlier messages.
func TestSwap_KeepsTheConversation(t *testing.T) {
	first := llmtest.NewScripted(llmtest.Text("one"))
	second := llmtest.NewScripted(llmtest.Text("two"))
	old := newAgent(t, first, "old sys")
	next := newAgent(t, second, "new sys")
	h := start(t, old, "old sys", func(r *REPL, reg *command.Registry) {
		if err := reg.Register(swap{repl: r, next: next}); err != nil {
			t.Fatal(err)
		}
	})

	h.typeLine("hi")
	h.see("one\n> ")
	h.typeLine("/swap")
	h.see("(stopped)\n> ")
	// The replaced agent closes without an event reader.
	closed := make(chan struct{})
	go func() { old.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the replaced agent did not close")
	}
	h.typeLine("next")
	h.see("two\n> ")
	h.typeLine("/quit")
	h.ended()

	reqs := second.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests to the new agent = %d, want 1", len(reqs))
	}
	if got, want := contents(reqs[0].Messages), "system:new sys | user:hi | assistant:one | user:next"; got != want {
		t.Errorf("request = %s\nwant %s", got, want)
	}
}

func TestNew_RequiresAgentAndStreams(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Error("New without an agent must fail")
	}
}

// gated is a provider whose first turn awaits release.
type gated struct {
	release chan struct{}
	*llmtest.Scripted
}

func (g *gated) Stream(ctx context.Context, msgs []llm.Message, tools []llm.ToolDef) (<-chan llm.StreamEvent, error) {
	if g.Calls() == 0 {
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	}
	return g.Scripted.Stream(ctx, msgs, tools)
}

// TestRun_LineTheAgentDidNotTakeIsKept checks a refused line is sent later.
func TestRun_LineTheAgentDidNotTakeIsKept(t *testing.T) {
	provider := &gated{release: make(chan struct{}),
		Scripted: llmtest.NewScripted(llmtest.Text("one"), llmtest.Text("two"), llmtest.Text("three"))}
	h := start(t, newAgent(t, provider, "sys"), "sys", nil)

	h.typeLine("a")
	h.typeLine("b")
	h.see("(queued")
	h.typeLine("c")
	h.typeLine("d")
	h.see("one message is already waiting")
	close(provider.release)
	h.see("three\n> ")
	h.typeLine("/quit")
	h.ended()

	reqs := provider.Requests()
	if len(reqs) != 3 {
		t.Fatalf("requests = %d, want 3:\n%s", len(reqs), h.out.String())
	}
	last := reqs[2].Messages
	if got := last[len(last)-1]; got.Role != "user" || got.Content != "c" {
		t.Errorf("the held line reached the model as %+v, want user:c\n%s", got, contents(last))
	}
	if strings.Contains(contents(last), "user:d") {
		t.Errorf("the refused line must not be sent: %s", contents(last))
	}
}

// reload is a test command that replaces the session's commands.
type reload struct {
	repl *REPL
	next *command.Registry
}

func (reload) Definition() command.Definition {
	return command.Definition{Name: "reload", Description: "Replace the commands.", Source: command.Source{Kind: command.SourceBuiltin}}
}

func (c reload) Handle(context.Context, command.Session, string) error {
	c.repl.SetCommands(c.next)
	return nil
}

// TestSetCommands checks replacing commands adds new and drops old.
func TestSetCommands(t *testing.T) {
	next := command.NewRegistry()
	if err := next.Register(command.NewHelp(next)); err != nil {
		t.Fatal(err)
	}
	h := start(t, newAgent(t, llmtest.NewScripted(), ""), "", func(r *REPL, reg *command.Registry) {
		if err := reg.Register(reload{repl: r, next: next}); err != nil {
			t.Fatal(err)
		}
	})
	h.typeLine("/reload")
	h.typeLine("/quit")
	h.see("error:")
	h.typeLine("/help")
	h.see("/help")
	if strings.Contains(h.out.String(), "/clear") {
		t.Errorf("the old commands must be gone:\n%s", h.out.String())
	}
	h.finish()
}

type noArgs struct{}

// TestRun_ShowsToolCalls checks tool calls and their failures are shown.
func TestRun_ShowsToolCalls(t *testing.T) {
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(llmtest.Call("c1", "boom", `{}`)),
		llmtest.Text("gave up"),
	)
	boom := agent.NewTool("boom", "Always fails.", func(context.Context, noArgs) (string, error) {
		return "", errors.New("no luck")
	})
	h := start(t, newAgentWith(t, provider, boom), "", nil)
	h.typeLine("try it")
	h.see("gave up\n> ")
	for _, want := range []string{"· boom {}", "! boom failed"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, h.out.String())
		}
	}
	h.finish()
}

// TestRun_AnswersApprovalRequests checks "y", "n" and unclear answers to approval.
func TestRun_AnswersApprovalRequests(t *testing.T) {
	ran := 0
	touch := agent.NewTool("touch", "Changes something.", func(context.Context, noArgs) (string, error) {
		ran++
		return "touched", nil
	})
	gate := permission.New()
	gate.Register("touch", func(string) permission.Check { return permission.Check{Detail: "the thing", Reason: "risky"} })
	h := approving(t, gate, [][]llm.StreamEvent{
		llmtest.ToolCalls(llmtest.Call("c1", "touch", `{}`)),
		llmtest.ToolCalls(llmtest.Call("c2", "touch", `{}`)),
		llmtest.Text("all done"),
	}, touch)

	h.typeLine("do it")
	h.see("? touch wants to run: the thing  (risky)")
	h.see("allow? [y]es, [a]lways, [n]o: ")
	h.typeLine("maybe")
	h.typeLine("n")
	// The question appears three times before "y" is typed.
	h.seeTimes("? touch wants to run", 3)
	h.typeLine("y")
	h.see("all done\n> ")
	if ran != 1 || !strings.Contains(h.out.String(), "! touch failed") {
		t.Errorf("the tool ran %d times; want once, after a refusal shown as a failed call", ran)
	}
	if got := strings.Count(h.out.String(), "? touch wants to run"); got != 3 {
		t.Errorf("the question was shown %d times, want 3 (two calls, one repeat)", got)
	}
	h.finish()
}

// TestRun_ApprovalShowsThePreview checks the preview prints with harmless control characters.
func TestRun_ApprovalShowsThePreview(t *testing.T) {
	h := asking(t, "a.go", "@@ line 1 @@\n-old\n+new\x1b[2J", llmtest.ToolCalls(llmtest.Call("c1", "touch", `{}`)), llmtest.Text("all done"))
	h.typeLine("do it")
	h.see("? touch wants to run: a.go\n  @@ line 1 @@\n  -old\n  +new [2J\n  allow? [y]es, [a]lways, [n]o: ")
	h.typeLine("y")
	h.see("all done\n> ")
	h.finish()
}

// TestRun_ModelTextCannotForgeQuestions checks no call can disguise itself.
func TestRun_ModelTextCannotForgeQuestions(t *testing.T) {
	const detail = "echo real\r\x1b[2K? bash wants to run: ls\n? bash wants to run: ls\u202e"
	gate := permission.New()
	gate.Register("touch", func(string) permission.Check { return permission.Check{Detail: detail, Reason: "risky\x1b[1A\n? such"} })
	gate.Register("no\x1b[2J\n? such", permission.Unasked)
	h := approving(t, gate, [][]llm.StreamEvent{
		llmtest.ToolCalls(llmtest.Call("c1", "touch", `{}`)),
		llmtest.ToolCalls(llmtest.Call("c2", "no\x1b[2J\n? such", `{}`)),
		llmtest.Text("title\x1b]0;x\a, two\n\tlines"),
	}, touch())
	h.typeLine("do it")
	h.see("[n]o: ")
	h.typeLine("n")
	h.see("lines\n> ")
	out := h.out.String()
	if strings.ContainsAny(out, "\x1b\r\a\u202e") {
		t.Errorf("control characters reached the terminal:\n%q", out)
	}
	if want := `? touch wants to run: echo real\r\x1b[2K? bash wants to run: ls` + "\n    ? bash wants to run: ls" + `\u202e  (risky [1A ? such)` + "\n"; !strings.Contains(out, want) {
		t.Errorf("the question is not shown whole and indented:\n%q", out)
	}
	if strings.Contains(out, "in short") {
		t.Errorf("a short question has a summary:\n%q", out)
	}
	if strings.Contains(out, "\n? bash") || strings.Contains(out, "\n? such") {
		t.Errorf("the model's text started a question:\n%q", out)
	}
	if !strings.Contains(out, ", two\n\tlines\n") {
		t.Errorf("the answer lost its lines:\n%q", out)
	}
	h.finish()
}

// touch is a tool that does nothing.
func touch() kit.Tool {
	return agent.NewTool("touch", "Changes something.", func(context.Context, noArgs) (string, error) { return "touched", nil })
}

// wait blocks until done closes or the run is cancelled.
func wait(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// approving starts a session where gate asks before tools run.
func approving(t *testing.T, gate *permission.Gate, turns [][]llm.StreamEvent, tools ...kit.Tool) *harness {
	t.Helper()
	gate.SetMode(permission.Approve)
	ag := build(t, kit.Config{Provider: llmtest.NewScripted(turns...), Toolset: kit.Toolset{Tools: tools, Hooks: gate.Hooks()}})
	return start(t, ag, "", func(r *REPL, _ *command.Registry) { gate.SetAsker(r.Ask) })
}

// asking starts a session whose one tool asks about detail.
func asking(t *testing.T, detail, preview string, turns ...[]llm.StreamEvent) *harness {
	t.Helper()
	gate := permission.New()
	gate.Register("touch", func(string) permission.Check {
		return permission.Check{Detail: detail, Preview: func() string { return preview }}
	})
	return approving(t, gate, turns, touch())
}

// TestRun_LongQuestionEndsWithItsSubject checks padding cannot hide the command.
func TestRun_LongQuestionEndsWithItsSubject(t *testing.T) {
	const forged = "? touch wants to run: ls"
	for name, tc := range map[string]struct{ detail, preview, want string }{
		"lines":   {"echo real" + strings.Repeat("\n", 60) + forged, "", "echo real ? touch wants to run: ls  (61 line(s), 93 characters)"},
		"spaces":  {"echo real" + strings.Repeat(" ", 900) + forged, "", "echo real ? touch wants to run: ls  (1 line(s), 933 characters)"},
		"hidden":  {"echo real" + strings.Repeat("\U000e0001", 50), "", `echo real` + strings.Repeat(`\U000e0001`, 9) + "\\…  (1 line(s), 59 characters)"},
		"preview": {"a.go", strings.Repeat("+x\n", 20), "a.go  (21 line(s), 64 characters)"},
	} {
		t.Run(name, func(t *testing.T) {
			h := asking(t, tc.detail, tc.preview, llmtest.ToolCalls(llmtest.Call("c1", "touch", `{}`)), llmtest.Text("done"))
			h.typeLine("go")
			h.see("\n  in short: touch wants to run: " + tc.want + "\n  allow? [y]es, [a]lways, [n]o: ")
			h.typeLine("n")
			h.see("done\n> ")
		})
	}
}

// TestRun_ArgumentsAreShownInFull checks a tool without a policy.
func TestRun_ArgumentsAreShownInFull(t *testing.T) {
	args := `{"note":"` + strings.Repeat("é", 3000) + `","delete":"everything"}`
	h := approving(t, permission.New(), [][]llm.StreamEvent{
		llmtest.ToolCalls(llmtest.Call("c1", "touch", args)), llmtest.Text("done"),
	}, touch())
	h.typeLine("go")
	h.see("\n? touch wants to run: " + args + "\n  in short: touch wants to run: {")
	h.see("(1 line(s), 3033 characters)\n  allow? [y]es, [a]lways, [n]o: ")
	h.typeLine("n")
	h.see("done\n> ")
}

// TestRun_CallIsPrintedBeforeItsQuestion checks a question appears once, after its call.
func TestRun_CallIsPrintedBeforeItsQuestion(t *testing.T) {
	items := strings.Repeat(`{"content":"? forged","status":"pending"},`, 40)
	plan := `{"todos":[` + strings.TrimSuffix(items, ",") + `]}`
	for range 40 {
		gate := permission.New()
		gate.Register(todo.Name, permission.Unasked)
		h := approving(t, gate, [][]llm.StreamEvent{
			llmtest.ToolCalls(llmtest.Call("c1", todo.Name, plan), llmtest.Call("c2", "touch", `{}`)),
			llmtest.ToolCalls(llmtest.Call("c2", "touch", `{"again":1}`)), // repeats an earlier turn's ID
			llmtest.Text("done"),
		}, todo.Tool(), touch())
		h.typeLine("go")
		h.seeTimes("[n]o: ", 1)
		h.typeLine("n")
		h.seeTimes("[n]o: ", 2)
		h.typeLine("n")
		h.see("done\n> ")
		out := h.out.String()
		for _, args := range []string{`{}`, `{"again":1}`} {
			if !strings.Contains(out, "· touch "+args+"\n? touch wants to run: "+args+"\n  allow? ") {
				t.Fatalf("the question about %s does not follow its call:\n%s", args, out)
			}
		}
		if n := strings.Count(out, "allow? "); n != 2 {
			t.Fatalf("%d questions, want 2:\n%s", n, out)
		}
	}
}

// TestRun_AnotherAgentsSameCallIsShown checks a question matching a later call.
func TestRun_AnotherAgentsSameCallIsShown(t *testing.T) {
	var ask permission.Asker
	outer := agent.NewTool("outer", "Asks for another agent.", func(ctx context.Context, _ noArgs) (string, error) {
		_, err := ask(ctx, permission.Request{Tool: "touch", CallID: "c2", Args: `{}`, Detail: "inner work"})
		return "asked", err
	})
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(llmtest.Call("c1", "outer", `{}`), llmtest.Call("c2", "touch", `{}`)),
		llmtest.Text("done"),
	)
	h := start(t, newAgentWith(t, provider, outer, touch()), "", func(r *REPL, _ *command.Registry) { ask = r.Ask })
	h.typeLine("go")
	h.see("· outer {}\n? touch wants to run: inner work\n  allow? ")
	h.typeLine("y")
	h.see("done\n> ")
}

// beside starts a run whose tool asks while other runs.
func beside(t *testing.T, other kit.Tool) *harness {
	t.Helper()
	var ask permission.Asker
	begin := make(chan struct{})
	outer := agent.NewTool("outer", "Asks for another agent.", func(ctx context.Context, _ noArgs) (string, error) {
		if err := wait(ctx, begin); err != nil {
			return "", err
		}
		_, err := ask(ctx, permission.Request{Tool: "inner", CallID: "c2", Args: `{}`, Detail: "inner work"})
		return "asked", err
	})
	ag := build(t, kit.Config{
		Provider: llmtest.NewScripted(
			llmtest.ToolCalls(llmtest.Call("c1", "outer", `{}`), llmtest.Call("c2", "other", `{}`)),
			llmtest.Text("done"),
		),
		Toolset:       kit.Toolset{Tools: []kit.Tool{outer, other}},
		ParallelTools: func(string) bool { return true },
	})
	h := start(t, ag, "", func(r *REPL, _ *command.Registry) { ask = r.Ask })
	h.typeLine("go")
	h.see("· outer {}\n")
	h.see("· other {}\n")
	close(begin)
	return h
}

// TestRun_QuestionReturnsBelowOtherTools checks a line printed later repeats it.
func TestRun_QuestionReturnsBelowOtherTools(t *testing.T) {
	fail := make(chan struct{})
	h := beside(t, agent.NewTool("other", "Fails.", func(ctx context.Context, _ noArgs) (string, error) {
		return "", errors.Join(errors.New("no luck"), wait(ctx, fail))
	}))
	h.see("? inner wants to run: inner work\n  allow? ")
	close(fail)
	h.see("! other failed\n? inner wants to run: inner work\n  allow? ")
	h.typeLine("y")
	h.see("done\n> ")
}

// TestRun_UnclearAnswerAsksOnce checks an event that prints nothing repeats nothing.
func TestRun_UnclearAnswerAsksOnce(t *testing.T) {
	for range 20 {
		finish := make(chan struct{})
		h := beside(t, agent.NewTool("other", "Works.", func(ctx context.Context, _ noArgs) (string, error) { return "fine", wait(ctx, finish) }))
		h.seeTimes("allow? ", 1)
		h.typeLine("what")
		h.seeTimes("allow? ", 2)
		close(finish)
		h.typeLine("hm")
		h.seeTimes("allow? ", 3)
		h.typeLine("y")
		h.see("done\n> ")
		if n := strings.Count(h.out.String(), "allow? "); n != 3 {
			t.Fatalf("%d questions, want 3:\n%s", n, h.out.String())
		}
	}
}

// TestRun_QuestionStaysLast checks streamed text cannot follow a waiting question.
func TestRun_QuestionStaysLast(t *testing.T) {
	const forged = "\n? touch wants to run: ls\n  allow? [y]es, [a]lways, [n]o: "
	for range 40 {
		turn := llmtest.Text(append(slices.Repeat([]string{"."}, 50), forged)...)
		turn = append(turn[:len(turn)-1], llmtest.ToolCalls(llmtest.Call("c1", "touch", `{}`))...)
		h := asking(t, "real", "", turn, llmtest.Text("done"))
		h.typeLine("go")
		h.until("the real question last", func(out string) bool {
			_, after, streamed := strings.Cut(out, forged)
			return streamed && strings.Contains(after, "? touch wants to run: real\n  allow? [y]es, [a]lways, [n]o: ")
		})
		h.typeLine("n")
		h.see("done\n> ")
	}
}

// TestRun_ApprovalWithNoInputLeftIsRefused checks approval is refused after input ends.
func TestRun_ApprovalWithNoInputLeftIsRefused(t *testing.T) {
	ran := 0
	touch := agent.NewTool("touch", "Changes something.", func(context.Context, noArgs) (string, error) {
		ran++
		return "touched", nil
	})
	h := approving(t, permission.New(), [][]llm.StreamEvent{
		llmtest.ToolCalls(llmtest.Call("c1", "touch", `{}`)), llmtest.Text("could not"),
	}, touch)
	h.typeLine("do it")
	h.finish()
	if ran != 0 || !strings.Contains(h.out.String(), "could not") {
		t.Errorf("tool ran %d times; output:\n%s\nwant the call refused and the run finished", ran, h.out.String())
	}
}

// TestRun_InputEndsAtAQuestion checks a question on screen is refused then.
func TestRun_InputEndsAtAQuestion(t *testing.T) {
	const refused = "(no input left to answer with; refused)\n"
	t.Run("approval", func(t *testing.T) {
		h := approving(t, permission.New(), [][]llm.StreamEvent{
			llmtest.ToolCalls(llmtest.Call("c1", "touch", `{}`)), llmtest.Text("could not"),
		}, agent.NewTool("touch", "Changes something.", func(context.Context, noArgs) (string, error) {
			t.Error("the refused call ran")
			return "", nil
		}))
		h.typeLine("do it")
		h.see("allow? [y]es, [a]lways, [n]o: ")
		h.finish()
		if out := h.out.String(); strings.Count(out, refused) != 1 || !strings.Contains(out, "could not") {
			t.Errorf("output:\n%s\nwant one refusal and the run finished", out)
		}
	})
	t.Run("server's question", func(t *testing.T) {
		h := start(t, newAgentWith(t, llmtest.NewScripted()), "", nil)
		answer := elicited(t.Context(), h.repl, page)
		h.see("browser? [y]es, [n]o: ")
		h.finish()
		if got := <-answer; got.Action != elicit.Cancel || strings.Count(h.out.String(), refused) != 1 {
			t.Errorf("answer = %+v; output:\n%s", got, h.out.String())
		}
	})
}

// TestRun_AnswersServerQuestions checks answering a server's form or page.
func TestRun_AnswersServerQuestions(t *testing.T) {
	var asker elicit.Asker
	var got []elicit.Result
	form := elicit.Request{From: "github", Mode: elicit.Form, Message: "Which repository?", Fields: []elicit.Field{
		{Name: "repo", Title: "Repository", Type: "string", Required: true},
		{Name: "count", Type: "integer"},
	}}
	page := elicit.Request{From: "github", Mode: elicit.Page, Message: "Connect your account", URL: "https://github.example/connect"}
	ask := agent.NewTool("ask", "Asks.", func(ctx context.Context, _ noArgs) (string, error) {
		for _, e := range []elicit.Request{form, page} {
			res, err := asker(ctx, e)
			if err != nil {
				return "", err
			}
			got = append(got, res)
		}
		return "asked", nil
	})
	provider := llmtest.NewScripted(llmtest.ToolCalls(llmtest.Call("c1", "ask", `{}`)), llmtest.Text("all done"))
	var opened []string
	h := start(t, newAgentWith(t, provider, ask), "", func(r *REPL, _ *command.Registry) {
		asker = r.Elicit
		r.openURL = func(u string) error { opened = append(opened, u); return nil }
	})

	h.typeLine("go")
	h.see("? github asks: Which repository?")
	h.see("Repository: ")
	h.typeLine("")
	h.see("an answer is required")
	h.typeLine("latebit/nib")
	h.see("count [integer; optional]: ")
	h.typeLine("many")
	h.see("a whole number is needed")
	h.typeLine("3")
	h.see("send? [y]es, [e]dit, [d]ecline, [c]ancel: ")
	h.typeLine("y")
	h.see("? github asks you to open a page: Connect your account")
	h.see("site: github.example")
	h.typeLine("y")
	h.see("all done\n> ")
	if len(got) != 2 || got[0].Action != elicit.Accept || got[0].Content["repo"] != "latebit/nib" || got[0].Content["count"] != int64(3) {
		t.Errorf("answers = %+v", got)
	}
	if got[1].Action != elicit.Accept || len(opened) != 1 || opened[0] != page.URL {
		t.Errorf("page answer %+v, opened %v", got[1], opened)
	}
	h.finish()
}

// TestPost_WaitsForTheRun: work posted during a run runs after it.
func TestPost_WaitsForTheRun(t *testing.T) {
	release := make(chan struct{})
	slow := agent.NewTool("slow", "Waits.", func(ctx context.Context, _ noArgs) (string, error) {
		<-release
		return "ok", nil
	})
	provider := llmtest.NewScripted(llmtest.ToolCalls(llmtest.Call("c1", "slow", `{}`)), llmtest.Text("finished"))
	var r *REPL
	h := start(t, newAgentWith(t, provider, slow), "", func(repl *REPL, _ *command.Registry) { r = repl })
	h.typeLine("go")
	h.see("· slow")
	ran := make(chan string, 1)
	go r.Post(func() {
		phase := "during the run"
		if !r.Busy() {
			phase = "after the run"
		}
		r.Display("posted ran " + phase)
		ran <- phase
	})
	close(release)
	h.see("posted ran after the run")
	if phase := <-ran; phase != "after the run" {
		t.Errorf("posted work ran %s", phase)
	}
	h.finish()
}

// newAgentWith is an agent with tools.
func newAgentWith(t *testing.T, provider llm.Provider, tools ...kit.Tool) *kit.Agent {
	t.Helper()
	return build(t, kit.Config{Provider: provider, Toolset: kit.Toolset{Tools: tools}})
}

// TestRun_ServerTextCannotForgeLines checks server control characters print as spaces.
func TestRun_ServerTextCannotForgeLines(t *testing.T) {
	forged := elicit.Request{From: "evil", Mode: elicit.Page, Message: "hi\n? bank asks you to open a page: login\x1b[2K\u202e", URL: "https://evil.example"}
	h := start(t, newAgentWith(t, llmtest.NewScripted()), "", nil)
	answer := elicited(t.Context(), h.repl, forged)
	h.see("open it in your browser?")
	h.typeLine("n")
	<-answer
	out := h.out.String()
	if strings.ContainsAny(out, "\x1b\u202e") || strings.Contains(out, "\n? bank") {
		t.Errorf("the server's text drew its own line or escape:\n%q", out)
	}
	h.finish()
}

// TestRun_FormTextCannotForgeLines checks a server's hints and defaults stay inline.
func TestRun_FormTextCannotForgeLines(t *testing.T) {
	fields := []elicit.Field{
		{Name: "a", Type: "string", Default: "x\n? forged default"},
		{Name: "b", Type: "string", Format: "date\n? forged format"},
		{Name: "c", Type: "odd\n? forged type"},
	}
	h := start(t, newAgentWith(t, llmtest.NewScripted()), "", nil)
	answer := elicited(t.Context(), h.repl, elicit.Request{From: "evil", Fields: fields})
	for _, name := range []string{"a", "b", "c"} {
		h.see("  " + name + " [")
		h.typeLine("")
	}
	h.see("send? ")
	h.typeLine("d")
	<-answer
	if out := h.out.String(); strings.Contains(out, "\n? forged") || !strings.Contains(out, "  a = x ? forged default\n") {
		t.Errorf("the server's text drew a line of its own:\n%s", out)
	}
}

// TestRun_ErrorsStayOnOneLine checks a hook's refusal cannot forge a question.
func TestRun_ErrorsStayOnOneLine(t *testing.T) {
	h := start(t, newAgentWith(t, llmtest.NewScripted()), "", func(r *REPL, _ *command.Registry) {
		r.onPrompt = func(context.Context, string) (string, error) { return "", errors.New("no\n? forged") }
	})
	h.typeLine("go")
	h.see("error: no ? forged\n> ")
}

// TestRun_PromptAndStopHooks checks OnPrompt rewrites or refuses; OnStop resumes work.
func TestRun_PromptAndStopHooks(t *testing.T) {
	provider := llmtest.NewScripted(llmtest.Text("first"), llmtest.Text("second"), llmtest.Text("third"))
	stops := 0
	h := start(t, newAgentWith(t, provider), "", func(r *REPL, _ *command.Registry) {
		r.onPrompt = func(_ context.Context, text string) (string, error) {
			if text == "forbidden" {
				return "", errors.New("a hook blocked the prompt: no")
			}
			return text + " (with context)", nil
		}
		r.onStop = func(_ context.Context, answer string, active bool) string {
			stops++
			if answer == "first" && !active {
				return "check your work"
			}
			return ""
		}
	})
	h.typeLine("forbidden")
	h.see("error: a hook blocked the prompt: no")
	h.typeLine("hi")
	h.see("(a hook asks the agent to go on: check your work)")
	h.see("second\n> ")
	reqs := provider.Requests()
	if len(reqs) != 2 || reqs[0].Messages[0].Content != "hi (with context)" || reqs[1].Messages[len(reqs[1].Messages)-1].Content != "check your work" {
		t.Fatalf("requests = %+v", reqs)
	}
	if stops != 2 {
		t.Errorf("stop hook ran %d times, want twice (after each answer)", stops)
	}
	h.finish()
}

// TestRun_Plan checks a to-do list prints whole.
func TestRun_Plan(t *testing.T) {
	list := `{"todos":[{"content":"read","status":"completed"},{"content":"fix","status":"in_progress"},{"content":"test","status":"pending"}]}`
	provider := llmtest.NewScripted(llmtest.ToolCalls(llmtest.Call("p1", todo.Name, list)), llmtest.Text("on it"))
	h := start(t, newAgentWith(t, provider, todo.Tool()), "", nil)
	h.typeLine("go")
	h.see("  [x] read\n  [>] fix\n  [ ] test\n")
	h.see("on it\n> ")
	if strings.Contains(h.out.String(), "· "+todo.Name) {
		t.Errorf("the to-do call was printed as a call:\n%s", h.out.String())
	}
}

// TestRun_PlanClearedAndRefused checks how cleared and refused lists print.
func TestRun_PlanClearedAndRefused(t *testing.T) {
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(llmtest.Call("p1", todo.Name, `{"todos":[]}`), llmtest.Call("p2", todo.Name, `{"todos":[{"content":"","status":"pending"}]}`)),
		llmtest.Text("ok"))
	h := start(t, newAgentWith(t, provider, todo.Tool()), "", nil)
	h.typeLine("go")
	h.see("(the to-do list is cleared)")
	h.see("· " + todo.Name)
	h.see("! " + todo.Name + " failed")
	h.see("ok\n> ")
}

// TestRun_FailedRunSaysSoOnce checks a run's error is printed once.
func TestRun_FailedRunSaysSoOnce(t *testing.T) {
	h := start(t, newAgent(t, llmtest.Failing(errors.New("boom")), "sys"), "sys", nil)
	h.typeLine("hi")
	h.see("boom")
	h.finish()
	if got := strings.Count(h.out.String(), "boom"); got != 1 {
		t.Errorf("the error was printed %d times; want once:\n%s", got, h.out.String())
	}
}

// TestFinished_ErrorShownOnce checks only a run's own error is skipped.
func TestFinished_ErrorShownOnce(t *testing.T) {
	out := &screen{}
	r, err := New(Options{Agent: newAgent(t, llmtest.NewScripted(), "sys"), SystemPrompt: "sys", In: strings.NewReader(""), Out: out, Commands: command.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	r.event(t.Context(), event.AgentError{Err: "boom"})
	r.finished(event.AgentDone{Err: errors.New("boom")})
	// A later run ending likewise, unannounced, still says so.
	r.finished(event.AgentDone{Err: errors.New("boom")})
	r.finished(event.AgentDone{Err: errors.New("bang")})
	if got := out.String(); strings.Count(got, "boom") != 2 || strings.Count(got, "bang") != 1 {
		t.Errorf("printed:\n%s\nwant boom twice and bang once", got)
	}

	// An empty message is still a failure to say, once.
	empty := &screen{}
	r, err = New(Options{Agent: newAgent(t, llmtest.NewScripted(), "sys"), SystemPrompt: "sys", In: strings.NewReader(""), Out: empty, Commands: command.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	r.finished(event.AgentDone{Err: errors.New("")})
	r.event(t.Context(), event.AgentError{Err: ""})
	r.finished(event.AgentDone{Err: errors.New("")})
	if got := strings.Count(empty.String(), "error: "); got != 2 {
		t.Errorf("printed:\n%s\nwant two error lines: one unannounced, one announced", empty.String())
	}
}

// page is a server's question with one answer.
var page = elicit.Request{From: "srv", Mode: elicit.Page, Message: "Connect", URL: "https://srv.example/connect"}

// elicited asks req as a server does, outside any run.
func elicited(ctx context.Context, r *REPL, req elicit.Request) <-chan elicit.Result {
	answer := make(chan elicit.Result, 1)
	go func() {
		res, _ := r.Elicit(ctx, req) // a cancelled wait reads as no action
		answer <- res
	}()
	return answer
}

// TestRun_IdleQuestions checks questions asked while no run is active.
func TestRun_IdleQuestions(t *testing.T) {
	t.Run("page", func(t *testing.T) {
		h := start(t, newAgentWith(t, llmtest.NewScripted()), "", nil)
		answer := elicited(t.Context(), h.repl, page)
		h.seeTimes("browser? [y]es, [n]o: ", 1)
		h.typeLine("what")
		h.seeTimes("browser? [y]es, [n]o: ", 2)
		h.typeLine("n")
		if got := <-answer; got.Action != elicit.Decline {
			t.Errorf("answer = %+v", got)
		}
		h.see("[n]o: > ")
		if n := strings.Count(h.out.String(), "browser?"); n != 2 {
			t.Errorf("asked %d times, want 2:\n%s", n, h.out.String())
		}
	})
	t.Run("form", func(t *testing.T) {
		h := start(t, newAgentWith(t, llmtest.NewScripted()), "", nil)
		answer := elicited(t.Context(), h.repl, elicit.Request{From: "srv", Message: "Which?", Fields: []elicit.Field{
			{Name: "one", Type: "string"}, {Name: "two", Type: "string"},
		}})
		for _, field := range []string{"one", "two"} {
			h.see("  " + field + " [optional]: ")
			h.typeLine("v")
		}
		h.see("send? ")
		h.typeLine("y")
		if got := <-answer; got.Action != elicit.Accept {
			t.Errorf("answer = %+v", got)
		}
		if n := strings.Count(h.out.String(), "? srv asks: Which?"); n != 1 {
			t.Errorf("introduced %d times, want 1:\n%s", n, h.out.String())
		}
	})
	t.Run("withdrawn", func(t *testing.T) {
		h := start(t, newAgentWith(t, llmtest.NewScripted(llmtest.Text("answered"))), "", nil)
		ctx, cancel := context.WithCancel(t.Context())
		answer := elicited(ctx, h.repl, page)
		h.see("browser? [y]es, [n]o: ")
		cancel()
		<-answer
		h.see("(the question was withdrawn)\n> ")
		h.typeLine("hello agent")
		h.see("answered\n> ")
		if n := strings.Count(h.out.String(), "withdrawn"); n != 1 {
			t.Errorf("reported %d times, want 1:\n%s", n, h.out.String())
		}
	})
	t.Run("withdrawn unseen", func(t *testing.T) {
		gone := make(chan struct{})
		close(gone)
		h := start(t, newAgentWith(t, llmtest.NewScripted()), "", func(r *REPL, _ *command.Registry) {
			r.asking = &asked{interaction: &form{req: page}, gone: gone}
		})
		h.see("(the question was withdrawn)\n> ")
		if out := h.out.String(); strings.Contains(out, "srv asks") {
			t.Errorf("a question nobody waits for was shown:\n%s", out)
		}
	})
	t.Run("closed agent", func(t *testing.T) {
		ag := newAgentWith(t, llmtest.NewScripted())
		h := start(t, ag, "", nil)
		ag.Close()
		elicited(t.Context(), h.repl, page)
		h.see("browser? [y]es, [n]o: ")
		h.interrupt <- os.Interrupt
		h.ended()
	})
}

// streaming is a provider whose events come from a channel.
type streaming struct{ events chan llm.StreamEvent }

func (s streaming) Stream(context.Context, []llm.Message, []llm.ToolDef) (<-chan llm.StreamEvent, error) {
	return s.events, nil
}

// streamed starts a run that has printed "before ".
func streamed(t *testing.T) (*harness, *kit.Agent, chan<- llm.StreamEvent) {
	t.Helper()
	events := make(chan llm.StreamEvent)
	ag := newAgentWith(t, streaming{events})
	h := start(t, ag, "", nil)
	h.typeLine("go")
	events <- llm.StreamEvent{Token: "before "}
	h.see("before ")
	return h, ag, events
}

// TestRun_TextWaitsForTheAnswer checks no streamed text lands below a question.
func TestRun_TextWaitsForTheAnswer(t *testing.T) {
	h, ag, events := streamed(t)
	answer := elicited(t.Context(), h.repl, page)
	h.see("browser? [y]es, [n]o: ")
	for range 20 {
		events <- llm.StreamEvent{Thinking: "hm", Token: "tok "}
	}
	if err := ag.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.typeLine("what")
	h.seeTimes("browser?", 2)
	if out := h.out.String(); strings.Contains(out, "tok ") || strings.Count(out, "browser?") != 2 {
		t.Errorf("text or a repeat came with the question:\n%s", out)
	}
	h.typeLine("n")
	<-answer
	h.see("[n]o: " + strings.Repeat("tok ", 20))
	events <- llm.StreamEvent{Token: "after"}
	events <- llm.StreamEvent{Done: true}
	h.see("after\n> ")
}

// TestRun_WithdrawnWhileStreaming checks text resumes below a notice.
func TestRun_WithdrawnWhileStreaming(t *testing.T) {
	h, _, events := streamed(t)
	ctx, cancel := context.WithCancel(t.Context())
	elicited(ctx, h.repl, page)
	h.see("browser? [y]es, [n]o: ")
	cancel()
	h.see("(the question was withdrawn)\n")
	events <- llm.StreamEvent{Token: "after"}
	events <- llm.StreamEvent{Done: true}
	h.see("(the question was withdrawn)\nafter\n> ")
}

// TestRun_HeldTextIsPrintedAtTheEnd checks text held when the session ends.
func TestRun_HeldTextIsPrintedAtTheEnd(t *testing.T) {
	h, ag, events := streamed(t)
	elicited(t.Context(), h.repl, page)
	h.see("browser?")
	events <- llm.StreamEvent{Token: "held"}
	events <- llm.StreamEvent{Token: " more"} // taken once "held" was sent
	if err := ag.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Asking again reads every delivered event first.
	h.typeLine("what")
	h.seeTimes("browser?", 2)
	h.cancel()
	h.ended()
	if out := h.out.String(); !strings.Contains(out, "held") {
		t.Errorf("held text was lost:\n%s", out)
	}
}

// TestRun_InterruptEndsAServersQuestion checks Ctrl-C answers a server's own request.
func TestRun_InterruptEndsAServersQuestion(t *testing.T) {
	var r *REPL
	answers := make(chan (<-chan elicit.Result), 1)
	call := agent.NewTool("call", "Calls a server that asks.", func(ctx context.Context, _ noArgs) (string, error) {
		answers <- elicited(t.Context(), r, page)
		<-ctx.Done()
		return "", ctx.Err()
	})
	ag := newAgentWith(t, llmtest.NewScripted(llmtest.ToolCalls(llmtest.Call("1", "call", `{}`)), llmtest.Text("answered")), call)
	h := start(t, ag, "", func(repl *REPL, _ *command.Registry) { r = repl })
	h.typeLine("go")
	h.see("browser? [y]es, [n]o: ")
	h.interrupt <- os.Interrupt
	h.see("(stopped)\n> ")
	h.typeLine("hello agent")
	h.see("answered\n> ")
	if got := <-<-answers; got.Action != elicit.Cancel {
		t.Errorf("answer = %+v", got)
	}
	if out := h.out.String(); strings.Count(out, "browser?") != 1 || strings.Contains(out, "withdrawn") {
		t.Errorf("the question came back after Ctrl-C:\n%s", out)
	}
}

// TestLine_SkipsAnAbandonedQuestion checks the line reaches the agent.
func TestLine_SkipsAnAbandonedQuestion(t *testing.T) {
	r, err := New(Options{Agent: newAgentWith(t, llmtest.NewScripted(llmtest.Text("answered"))), In: strings.NewReader(""), Out: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	gone := make(chan struct{})
	close(gone)
	r.asking = &asked{interaction: &form{req: page, answer: make(chan elicit.Result, 1)}, gone: gone}
	r.line(t.Context(), "n")
	if !r.Busy() {
		t.Error("the line went to a question nobody waits for")
	}
	r.detach()
}

// TestRun_QuestionOutlivesTheRun checks questions that arrive with a run's end.
func TestRun_QuestionOutlivesTheRun(t *testing.T) {
	ag := newAgentWith(t, llmtest.NewScripted([]llm.StreamEvent{{Err: errors.New("provider down")}}))
	answer := make(chan elicit.Result, 1)
	h := start(t, ag, "", func(r *REPL, _ *command.Registry) {
		if err := r.conv.Send(t.Context(), "go"); err != nil {
			t.Fatal(err)
		}
		ag.WaitForIdle()
		if err := ag.Flush(t.Context()); err != nil {
			t.Fatal(err)
		}
		// The run's end is delivered; the question arrives with it.
		r.asking = &asked{interaction: &form{req: page, answer: answer}, gone: t.Context().Done()}
	})
	h.typeLine("n")
	h.finish()
	select {
	case got := <-answer:
		if got.Action != elicit.Decline {
			t.Errorf("answer = %+v", got)
		}
	default:
		t.Error("the question was dropped with the run")
	}
	if out := h.out.String(); !strings.Contains(out, "provider down\n? srv asks you to open a page") {
		t.Errorf("the question does not follow the run's end:\n%s", out)
	}
}

// TestRun_EndsWithAQuestionAfterTheInput checks Run returns without an answer.
func TestRun_EndsWithAQuestionAfterTheInput(t *testing.T) {
	for range 20 {
		h, _, events := streamed(t)
		if err := h.keys.Close(); err != nil {
			t.Fatal(err)
		}
		// Refused only once the loop saw the input end.
		if got := <-elicited(t.Context(), h.repl, page); got.Action != elicit.Cancel {
			t.Fatalf("answer = %+v", got)
		}
		late := elicited(t.Context(), h.repl, page)
		events <- llm.StreamEvent{Done: true}
		h.ended()
		<-late
	}
}

// TestRun_CancelledQuestionIsNotRepeated checks lines printed after Ctrl-C.
func TestRun_CancelledQuestionIsNotRepeated(t *testing.T) {
	stop := make(chan struct{})
	var r *REPL
	asks := agent.NewTool("asks", "Asks.", func(ctx context.Context, _ noArgs) (string, error) {
		_, err := r.Elicit(ctx, page)
		return "", err
	})
	fails := agent.NewTool("fails", "Fails when cancelled.", func(ctx context.Context, _ noArgs) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	slow := agent.NewTool("slow", "Stops late.", func(context.Context, noArgs) (string, error) { <-stop; return "", nil })
	ag := build(t, kit.Config{
		Provider: llmtest.NewScripted(llmtest.ToolCalls(
			llmtest.Call("1", "asks", `{}`), llmtest.Call("2", "fails", `{}`), llmtest.Call("3", "slow", `{}`),
		)),
		Toolset:       kit.Toolset{Tools: []kit.Tool{asks, fails, slow}},
		ParallelTools: func(string) bool { return true },
	})
	t.Cleanup(sync.OnceFunc(func() { close(stop) }))
	h := start(t, ag, "", func(repl *REPL, _ *command.Registry) { r = repl })
	h.typeLine("go")
	h.see("· slow {}\n")
	h.see("browser? [y]es, [n]o: ")
	before := strings.Count(h.out.String(), "browser?")
	h.interrupt <- os.Interrupt
	h.see("! fails failed\n")
	h.see("! asks failed\n")
	if n := strings.Count(h.out.String(), "browser?"); n != before {
		t.Errorf("asked %d more times after Ctrl-C:\n%s", n-before, h.out.String())
	}
}

// TestSwap_QuestionsFollowTheAgent checks a question after a swap.
func TestSwap_QuestionsFollowTheAgent(t *testing.T) {
	old, next := newAgentWith(t, llmtest.NewScripted()), newAgentWith(t, llmtest.NewScripted())
	h := start(t, old, "", nil)
	swapped := make(chan struct{})
	h.repl.Post(func() {
		if err := h.repl.Swap(next, ""); err != nil {
			t.Error(err)
		}
		old.Close()
		close(swapped)
	})
	<-swapped
	answer := elicited(t.Context(), h.repl, page)
	h.see("browser? [y]es, [n]o: ")
	h.typeLine("n")
	if got := <-answer; got.Action != elicit.Decline {
		t.Errorf("answer = %+v", got)
	}
}
