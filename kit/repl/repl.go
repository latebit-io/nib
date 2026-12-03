// Package repl drives an agent from a line-based terminal: a prompt,
// streamed output, a way to stop a run, replies while it works, and
// slash commands. It is a session without a TUI.
package repl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/latebit-io/nib/ai/oauth"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/command"
	"github.com/latebit-io/nib/kit/event"
	"github.com/latebit-io/nib/kit/internal/conversation"
	"github.com/latebit-io/nib/kit/internal/termsafe"
	"github.com/latebit-io/nib/kit/tools/todo"
)

// maxArgPreview is how much of a tool call's arguments one line shows.
const maxArgPreview = 100

// Options configures a [REPL]. Agent, In and Out are required.
type Options struct {
	// Agent is the agent the session talks to.
	Agent *kit.Agent
	// SystemPrompt is the agent's system prompt. It is needed again
	// when a conversation continues in a new run.
	SystemPrompt string
	// In is where lines are read from. Its end ends the session.
	In io.Reader
	// Out is where everything is printed.
	Out io.Writer
	// Commands handles lines that start with a slash. Nil means none.
	Commands *command.Registry
	// Interrupt delivers Ctrl-C: it stops the active run, or ends the
	// session when no run is active. Nil means no interrupts.
	Interrupt <-chan os.Signal
	// OnPrompt sees each prompt before the agent does and returns what
	// to send instead, or an error to refuse it. Nil sends it as typed.
	OnPrompt func(ctx context.Context, text string) (string, error)
	// OnStop is called when the agent has finished answering, with its
	// answer; a non-empty return is sent to it as the next message.
	// active says the agent is answering such a message. Nil means none.
	OnStop func(ctx context.Context, answer string, active bool) string
}

// prompt is printed when the session wants a line.
const prompt = "> "

// REPL is one interactive session. It is driven by [REPL.Run] on one
// goroutine; commands call its methods from inside that loop.
type REPL struct {
	in        io.Reader
	out       io.Writer
	commands  *command.Registry
	interrupt <-chan os.Signal
	openURL   func(string) error // opens a page a server asks the person to visit
	onPrompt  func(context.Context, string) (string, error)
	onStop    func(context.Context, string, bool) string
	asks      chan interaction // questions on their way into the loop
	posted    chan func()      // work handed to the loop from other goroutines
	stopped   chan struct{}    // closed when Run returns
	deferred  []func()         // posted work waiting for the run to end

	conv    *conversation.Conversation // the agent and what was said so far
	pending string                     // a line typed during a run that the agent did not take
	asking  interaction                // the question the person is answering
	ended   bool                       // the input is at its end: nobody can answer
	midLine bool                       // output so far does not end with a newline
	quit    bool
}

// New returns a session on opts.Agent, subscribed to its events.
func New(opts Options) (*REPL, error) {
	if opts.Agent == nil || opts.In == nil || opts.Out == nil {
		return nil, errors.New("repl: Agent, In and Out are required")
	}
	r := &REPL{
		in: opts.In, out: opts.Out, commands: opts.Commands, interrupt: opts.Interrupt,
		openURL: oauth.OpenBrowser, onPrompt: opts.OnPrompt, onStop: opts.OnStop,
		asks:    make(chan interaction),
		posted:  make(chan func()),
		stopped: make(chan struct{}),
	}
	var err error
	if r.conv, err = conversation.New(opts.Agent, opts.SystemPrompt); err != nil {
		return nil, fmt.Errorf("repl: %w", err)
	}
	return r, nil
}

// Run reads lines and prints the agent's output until the input ends,
// the person quits, or ctx is cancelled. A run still active at the end
// of input is allowed to finish. The caller closes the agent afterwards.
func (r *REPL) Run(ctx context.Context) error {
	defer close(r.stopped)
	defer r.detach()
	// Cancelled on return, so the reader does not wait on a line nobody
	// takes. It can still sit in Read until In is closed.
	readCtx, stopReading := context.WithCancel(ctx)
	defer stopReading()
	lines := make(chan string)
	go readLines(readCtx, r.in, lines)
	r.prompt()
	// After the end of input, only a run in progress keeps the loop alive.
	for !r.quit && (lines != nil || r.Busy()) {
		// One question at a time: the next waits until this one is answered.
		asks := r.asks
		if r.asking != nil {
			asks = nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-r.interrupt:
			if !r.Busy() {
				r.println("")
				return nil
			}
			r.conv.Cancel()
		case line, ok := <-lines:
			if !ok {
				lines = nil
				r.ended = true
				r.refuse()
				continue
			}
			r.line(ctx, line)
		case in := <-asks:
			r.asking = in
			if r.ended {
				r.refuse()
				continue
			}
			in.show(r)
		case fn := <-r.posted:
			r.deferred = append(r.deferred, fn)
			if r.runDeferred() {
				r.promptUnlessRunning()
			}
		case ev := <-r.conv.Events():
			r.event(ctx, ev)
		}
	}
	return nil
}

// readLines sends each line of in, then closes out.
func readLines(ctx context.Context, in io.Reader, out chan<- string) {
	defer close(out)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		select {
		case out <- scanner.Text():
		case <-ctx.Done():
			return
		}
	}
	// A read error ends the session the same way the end of input does.
}

// line handles one line the person typed.
func (r *REPL) line(ctx context.Context, line string) {
	// During a run the output stream is the agent's; otherwise ask again.
	defer r.promptUnlessRunning()
	r.midLine = false // the person's Enter ended the line
	line = strings.TrimSpace(line)
	if line != "" {
		r.conv.PersonSpoke()
	}
	// While a question waits, a line is its answer.
	if r.asking != nil {
		if r.asking.take(r, line) {
			r.asking = nil
		}
		return
	}
	if line == "" {
		return
	}
	if r.commands != nil {
		matched, err := r.commands.Dispatch(ctx, r, line, command.WithBusyCheck(r.Busy))
		if errors.Is(err, command.ErrTurnInFlight) {
			r.println("(the agent is working; press Ctrl-C to stop it first)")
		} else if err != nil {
			r.println("error: " + err.Error())
		}
		if matched {
			return
		}
	}
	if err := r.SubmitPrompt(ctx, line); err != nil {
		r.println("error: " + err.Error())
	}
}

// Display prints text without involving the model. It implements
// [command.Session].
func (r *REPL) Display(text string) { r.println(text) }

// SubmitPrompt sends text to the agent as the person's message: a new
// run, a reply to a parked one, or a follow-up queued behind the work
// in progress. It implements [command.Session].
func (r *REPL) SubmitPrompt(ctx context.Context, text string) error {
	if r.onPrompt != nil {
		var err error
		if text, err = r.onPrompt(ctx, text); err != nil {
			return err
		}
	}
	return r.send(ctx, text)
}

// send gives text to the agent as SubmitPrompt does, without OnPrompt.
func (r *REPL) send(ctx context.Context, text string) error {
	if !r.Busy() {
		return r.conv.Send(ctx, text)
	}
	// A refusal means the agent's queue is full or the run just
	// ended. Either way the line is kept and sent when it can be.
	if !r.conv.Reply(ctx, text) {
		if r.pending != "" {
			return errors.New("one message is already waiting; press Ctrl-C to stop the run")
		}
		r.pending = text
	}
	r.println("(queued; the agent reads it after the current step)")
	return nil
}

// flush sends a held line now that the run has parked or ended. A
// parked run that still does not take it keeps it for the next chance.
func (r *REPL) flush(ctx context.Context) {
	text := r.pending
	if text == "" {
		return
	}
	r.pending = ""
	switch r.conv.Phase() {
	case conversation.Waiting:
		if !r.conv.Reply(ctx, text) {
			r.pending = text
		}
	case conversation.Idle:
		if err := r.conv.Send(ctx, text); err != nil {
			r.println("error: your queued message was not sent: " + err.Error())
		}
	}
}

// planMarks show where each step of the to-do list stands.
var planMarks = map[todo.Status]string{todo.Pending: "[ ]", todo.InProgress: "[>]", todo.Completed: "[x]"}

// printPlan prints the to-do list a call set, a step a line, from the
// arguments it ran with.
func (r *REPL) printPlan(args string) {
	items, err := todo.Parse(args)
	if err != nil {
		return // the tool refused it too, and said why to the model
	}
	if len(items) == 0 {
		r.println("  (the to-do list is cleared)")
	}
	for _, item := range items {
		r.println("  " + planMarks[item.Status] + " " + termsafe.Line(item.Content, maxArgPreview))
	}
}

// event prints one event from the agent, once the conversation has
// followed the run through it.
func (r *REPL) event(ctx context.Context, ev event.Event) {
	r.conv.Observe(ev)
	switch e := ev.(type) {
	case event.AgentToken:
		r.print(e.Text)
	case event.AgentToolCall:
		// A to-do list is shown whole once it is set, not as a call; one the
		// tool will refuse is shown as the call it is.
		if _, err := todo.Parse(e.Args); e.Name == todo.Name && err == nil {
			return
		}
		// Arguments the model wrote may hold escape sequences: made safe.
		r.println("· " + e.Name + " " + termsafe.Line(e.Args, maxArgPreview))
	case event.AgentToolResult:
		if e.Name == todo.Name && !e.IsError {
			r.printPlan(e.Args)
		}
		if e.IsError {
			r.println("  ! " + e.Name + " failed")
		}
	case event.AgentError:
		r.println("error: " + termsafe.Text(e.Err))
	case event.AgentWaiting:
		r.flush(ctx)
		r.runDeferred()
		r.stopHook(ctx, r.conv.LastAnswer())
		r.promptUnlessRunning()
	case event.AgentDone:
		r.finished(e)
		// A stopped run takes its queued line with it: the person hit Ctrl-C.
		if errors.Is(e.Err, kit.ErrAborted) {
			r.pending = ""
		}
		r.flush(ctx)
		r.runDeferred()
		if e.Success {
			r.stopHook(ctx, e.FinalText)
		}
		r.promptUnlessRunning()
	}
}

// stopHook asks OnStop, once the agent has finished answering and
// nothing else set it going, whether to send it back to work.
func (r *REPL) stopHook(ctx context.Context, answer string) {
	sent, err := r.conv.Continue(ctx, r.onStop, answer)
	if sent != "" {
		r.println(conversation.ContinueNote(sent))
	}
	if err != nil {
		r.println("error: " + err.Error())
	}
}

// Post hands fn to the session's loop, which runs it while the agent is
// not working, so a rebuilt agent never cuts a step short. Any goroutine
// may call it; after the session ends it does nothing.
func (r *REPL) Post(fn func()) {
	select {
	case r.posted <- fn:
	case <-r.stopped:
	}
}

// runDeferred runs posted work unless the agent is working, and
// reports whether it ran any.
func (r *REPL) runDeferred() bool {
	if r.Busy() || len(r.deferred) == 0 {
		return false
	}
	work := r.deferred
	r.deferred = nil
	for _, fn := range work {
		fn()
	}
	return true
}

// finished says how a run ended, when that needs saying.
func (r *REPL) finished(done event.AgentDone) {
	r.asking = nil // the run is over, and with it the wait for an answer
	switch {
	case errors.Is(done.Err, kit.ErrAborted):
		r.println("(stopped)")
	case !done.Success && done.Err != nil:
		r.println("error: " + done.Err.Error())
	}
}

// stopRun cancels an active or parked run and waits for it to end.
func (r *REPL) stopRun() {
	if done, ran := r.conv.Stop(); ran {
		r.finished(done)
	}
}

// detach ends any run and releases the subscription.
func (r *REPL) detach() {
	r.stopRun()
	r.conv.Close()
}

// Swap makes next the session's agent and keeps the conversation. A
// command uses it after rebuilding the agent with different tools. The
// caller closes the previous agent once Swap returns.
func (r *REPL) Swap(next *kit.Agent, systemPrompt string) error {
	r.stopRun()
	if err := r.conv.Swap(next, systemPrompt); err != nil {
		return fmt.Errorf("repl: %w", err)
	}
	return nil
}

// SetCommands replaces the slash commands, for a host whose commands
// change during the session. Nil means none.
func (r *REPL) SetCommands(commands *command.Registry) { r.commands = commands }

// Clear forgets the conversation, stopping any run first.
func (r *REPL) Clear() {
	r.stopRun()
	r.conv.Clear()
}

// Quit ends the session after the current line.
func (r *REPL) Quit() { r.quit = true }

// Busy reports whether the agent is working on a run.
func (r *REPL) Busy() bool { return r.conv.Phase() == conversation.Running }

// print writes text as it streams.
func (r *REPL) print(text string) {
	if text == "" {
		return
	}
	r.write(text)
	r.midLine = !strings.HasSuffix(text, "\n")
}

// println writes text on a line of its own.
func (r *REPL) println(text string) {
	if r.midLine {
		r.write("\n")
	}
	r.write(text + "\n")
	r.midLine = false
}

// prompt asks for the next line. The cursor stays after it, so output
// before the person types starts on a new line.
func (r *REPL) prompt() {
	if r.midLine {
		r.write("\n")
	}
	r.write(prompt)
	r.midLine = true
}

// promptUnlessRunning asks for a line when one is wanted.
func (r *REPL) promptUnlessRunning() {
	if !r.Busy() {
		r.prompt()
	}
}

// write sends text to Out. A terminal that went away cannot be told
// about it, so the error is dropped; the session ends at end of input.
func (r *REPL) write(text string) {
	_, _ = io.WriteString(r.out, text)
}
