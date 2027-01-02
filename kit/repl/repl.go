// Package repl drives an agent from a line-based terminal.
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

// maxArgPreview caps the tool-call arguments shown on one line.
const maxArgPreview = 100

// Options configures a [REPL]. Agent, In and Out are required.
type Options struct {
	// Agent is the agent the session talks to.
	Agent *kit.Agent
	// SystemPrompt is the agent's system prompt.
	SystemPrompt string
	// In is where lines are read from.
	In io.Reader
	// Out is where everything is printed.
	Out io.Writer
	// Commands handles lines that start with a slash.
	Commands *command.Registry
	// Interrupt delivers Ctrl-C to the session.
	Interrupt <-chan os.Signal
	// OnPrompt sees each prompt and returns what to send.
	OnPrompt func(ctx context.Context, text string) (string, error)
	// OnStop receives the agent's finished answer.
	OnStop func(ctx context.Context, answer string, active bool) string
}

// prompt is printed when the session wants a line.
const prompt = "> "

// REPL is one interactive session.
type REPL struct {
	in        io.Reader
	out       io.Writer
	commands  *command.Registry
	interrupt <-chan os.Signal
	openURL   func(string) error // opens a page a server asks the person to visit
	onPrompt  func(context.Context, string) (string, error)
	onStop    func(context.Context, string, bool) string
	asks      chan *asked   // questions on their way into the loop
	posted    chan func()   // work handed to the loop from other goroutines
	stopped   chan struct{} // closed when Run returns
	deferred  []func()      // posted work waiting for the run to end

	conv    *conversation.Conversation // the agent and what was said so far
	pending string                     // a typed line the running agent did not take
	asking  *asked                     // the question the person is answering, or nil
	held    strings.Builder            // text streamed while a question waits
	shown   *string                    // the error the current run printed, or nil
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
		asks:    make(chan *asked),
		posted:  make(chan func()),
		stopped: make(chan struct{}),
	}
	var err error
	if r.conv, err = conversation.New(opts.Agent, opts.SystemPrompt); err != nil {
		return nil, fmt.Errorf("repl: %w", err)
	}
	return r, nil
}

// Run reads lines and prints the agent's output.
func (r *REPL) Run(ctx context.Context) error {
	defer close(r.stopped)
	defer r.detach()
	// The reader's context is cancelled on return.
	readCtx, stopReading := context.WithCancel(ctx)
	defer stopReading()
	lines := make(chan string)
	go readLines(readCtx, r.in, lines)
	r.prompt()
	for {
		r.settle(ctx, lines == nil)
		// Past end of input, the loop runs while busy.
		if r.quit || (lines == nil && !r.Busy()) {
			return nil
		}
		// The next question waits until this one is answered.
		asks, gone := r.asks, (<-chan struct{})(nil)
		if r.asking != nil {
			asks, gone = nil, r.asking.gone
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
			// Cancels a server's question, which outlives the run.
			if r.waiting() {
				r.asking.cancel()
			}
			r.asking = nil
		case line, ok := <-lines:
			if !ok {
				lines = nil
				continue
			}
			r.line(ctx, line)
		case r.asking = <-asks: // settle shows it
		case <-gone:
			if r.asking.seen || !r.Busy() {
				r.println("(the question was withdrawn)")
			}
			r.asking = nil
			r.promptUnlessRunning()
		case fn := <-r.posted:
			r.deferred = append(r.deferred, fn)
			if r.runDeferred() {
				r.promptUnlessRunning()
			}
		case ev := <-r.conv.Events():
			r.conv.Observe(ev)
			r.event(ctx, ev)
		}
	}
}

// settle keeps a waiting question last; ended refuses it.
func (r *REPL) settle(ctx context.Context, ended bool) {
	if r.asking != nil && (ended || !r.asking.last) {
		r.conv.Drain(func(ev event.Event) { r.event(ctx, ev) })
		switch {
		case !r.waiting(): // nobody waits for an answer
		case ended:
			r.println("(no input left to answer with; refused)")
			r.asking.cancel()
			r.asking = nil
		default:
			r.asking.show(r)
			r.asking.last, r.asking.seen = true, true
		}
	}
	if r.asking == nil {
		r.release()
	}
}

// release prints the text held back for a question.
func (r *REPL) release() {
	text := r.held.String()
	r.held.Reset()
	r.print(text)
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
	// A read error also closes out, ending the session.
}

// line handles one line the person typed.
func (r *REPL) line(ctx context.Context, line string) {
	// Prompts again on return unless a run is active.
	defer r.promptUnlessRunning()
	r.midLine = false // the person's Enter ended the line
	line = strings.TrimSpace(line)
	if line != "" {
		r.conv.PersonSpoke()
	}
	// While a question waits, a line is its answer.
	if r.waiting() {
		if r.asking.take(r, line) {
			r.asking = nil
		} else {
			r.asking.last = true // take asked again itself
		}
		return
	}
	r.asking = nil
	if line == "" {
		return
	}
	if r.commands != nil {
		matched, err := r.commands.Dispatch(ctx, r, line, command.WithBusyCheck(r.Busy))
		if errors.Is(err, command.ErrTurnInFlight) {
			r.println("(the agent is working; press Ctrl-C to stop it first)")
		} else if err != nil {
			r.trouble(err)
		}
		if matched {
			return
		}
	}
	if err := r.SubmitPrompt(ctx, line); err != nil {
		r.trouble(err)
	}
}

// trouble prints err on one line.
func (r *REPL) trouble(err error) { r.println("error: " + err.Error()) }

// Display prints text without involving the model. It implements
// [command.Session].
func (r *REPL) Display(text string) { r.block(text) }

// SubmitPrompt sends the agent text as the person's message.
func (r *REPL) SubmitPrompt(ctx context.Context, text string) error {
	if r.onPrompt != nil {
		var err error
		if text, err = r.onPrompt(ctx, text); err != nil {
			return err
		}
	}
	return r.send(ctx, text)
}

// send is SubmitPrompt without OnPrompt.
func (r *REPL) send(ctx context.Context, text string) error {
	if !r.Busy() {
		return r.conv.Send(ctx, text)
	}
	// A refused line is kept and sent later.
	if !r.conv.Reply(ctx, text) {
		if r.pending != "" {
			return errors.New("one message is already waiting; press Ctrl-C to stop the run")
		}
		r.pending = text
	}
	r.println("(queued; the agent reads it after the current step)")
	return nil
}

// flush sends the held line, keeping it if refused.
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
			r.trouble(fmt.Errorf("your queued message was not sent: %w", err))
		}
	}
}

// planMarks show where each step of the to-do list stands.
var planMarks = map[todo.Status]string{todo.Pending: "[ ]", todo.InProgress: "[>]", todo.Completed: "[x]"}

// printPlan prints args' to-do list, one step a line.
func (r *REPL) printPlan(args string) {
	items, err := todo.Parse(args)
	if err != nil {
		return // the tool refused it too, telling the model why
	}
	if len(items) == 0 {
		r.println("  (the to-do list is cleared)")
	}
	for _, item := range items {
		r.println("  " + planMarks[item.Status] + " " + termsafe.Line(item.Content, maxArgPreview))
	}
}

// event prints ev, which the conversation has observed.
func (r *REPL) event(ctx context.Context, ev event.Event) {
	switch e := ev.(type) {
	case event.AgentToken:
		r.held.WriteString(e.Text) // settle prints it
		return
	case nil, event.AgentThought:
		return // nothing to show
	}
	r.release()
	switch e := ev.(type) {
	case event.AgentToolCall:
		// A to-do call that parses is not shown here.
		if e.Name == todo.Name {
			if _, err := todo.Parse(e.Args); err == nil {
				return
			}
		}
		// Prints the model's name and arguments on one line.
		r.println("· " + termsafe.Line(e.Name, maxArgPreview) + " " + termsafe.Line(e.Args, maxArgPreview))
	case event.AgentToolResult:
		if e.Name == todo.Name && !e.IsError {
			r.printPlan(e.Args)
		}
		if e.IsError {
			r.println("  ! " + termsafe.Line(e.Name, maxArgPreview) + " failed")
		}
	case event.AgentError:
		r.shown = &e.Err
		r.println("error: " + e.Err)
	case event.AgentWaiting:
		r.flush(ctx)
		r.runDeferred()
		r.stopHook(ctx, r.conv.LastAnswer())
		r.promptUnlessRunning()
	case event.AgentDone:
		r.finished(e)
		// A stopped run drops its queued line.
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

// stopHook asks OnStop whether the agent should continue working.
func (r *REPL) stopHook(ctx context.Context, answer string) {
	sent, err := r.conv.Continue(ctx, r.onStop, answer)
	if sent != "" {
		r.println(conversation.ContinueNote(sent))
	}
	if err != nil {
		r.trouble(err)
	}
}

// Post hands fn to the session's loop.
func (r *REPL) Post(fn func()) {
	select {
	case r.posted <- fn:
	case <-r.stopped:
	}
}

// runDeferred runs posted work when idle, reporting whether any ran.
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
	r.release()
	// Questions from outside the run stay open.
	if !r.waiting() {
		r.asking = nil
	}
	shown := r.shown
	r.shown = nil
	switch {
	case errors.Is(done.Err, kit.ErrAborted):
		r.println("(stopped)")
	case !done.Success && done.Err != nil && (shown == nil || done.Err.Error() != *shown):
		r.trouble(done.Err)
	}
}

// stopRun cancels an active or parked run and waits.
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

// Swap makes next the session's agent, keeping the conversation.
func (r *REPL) Swap(next *kit.Agent, systemPrompt string) error {
	r.stopRun()
	if err := r.conv.Swap(next, systemPrompt); err != nil {
		return fmt.Errorf("repl: %w", err)
	}
	return nil
}

// SetCommands replaces the slash commands.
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

// println writes text as one line of its own.
func (r *REPL) println(text string) { r.block(termsafe.Text(text)) }

// block writes text of one or more lines, starting afresh.
func (r *REPL) block(text string) {
	if r.midLine {
		r.write("\n")
	}
	r.write(text + "\n")
	r.midLine = false
}

// prompt asks for the next line; the cursor stays after.
func (r *REPL) prompt() {
	if r.midLine {
		r.write("\n")
	}
	r.write(prompt)
	r.midLine = true
}

// promptUnlessRunning asks for a line when one is wanted.
func (r *REPL) promptUnlessRunning() {
	if !r.Busy() && r.asking == nil {
		r.prompt()
	}
}

// write sends text to Out without control characters, dropping errors.
func (r *REPL) write(text string) {
	if r.asking != nil {
		r.asking.last = false
	}
	_, _ = io.WriteString(r.out, termsafe.Lines(text))
}
