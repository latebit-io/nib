package acp

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/command"
	"github.com/latebit-io/nib/kit/event"
	"github.com/latebit-io/nib/kit/internal/conversation"
	"github.com/latebit-io/nib/kit/internal/jsonrpc"
	"github.com/latebit-io/nib/kit/internal/picture"
	"github.com/latebit-io/nib/kit/permission"
)

// maxOutput bounds the tool output one update carries to the editor.
const maxOutput = 16 << 10

// SessionOptions configures a [Session]. Client and Agent are required.
type SessionOptions struct {
	// Client is the editor's side, from [OpenRequest].
	Client *Client
	// Agent is the agent the session talks to.
	Agent *kit.Agent
	// SystemPrompt is the agent's system prompt. It is needed again
	// when a conversation continues in a new run.
	SystemPrompt string
	// Notes is shown to the person before the first answer: what the
	// session started without. An editor does not show stderr.
	Notes string
	// OnPrompt sees each prompt before the agent does and returns what
	// to send instead, or an error to refuse it. Nil sends it as it came.
	OnPrompt func(ctx context.Context, text string) (string, error)
	// OnStop is called when the agent has finished answering, with its
	// answer; a non-empty return is sent to it as the next message.
	// active says the agent is answering such a message. Nil means none.
	OnStop func(ctx context.Context, answer string, active bool) string
	// Describe says how each tool call is shown. Nil shows the tool's name.
	Describe Describer
	// Modes are the modes the editor lets the person choose from, and
	// Mode the one the session starts in. No modes means no choice.
	Modes []Mode
	Mode  string
	// OnMode applies a mode the person chose in the editor.
	OnMode func(id string)
	// ContextSize is the model's context window in tokens, for the
	// editor's usage display. Zero or less reports no usage.
	ContextSize int
	// OnClose releases what the host holds for the session: the agent,
	// its tools. It is called once, after the last run has ended.
	OnClose func()
}

// Session is one conversation an editor has with an agent. The server
// drives it; a host's commands talk to it from inside a prompt, or from
// work handed over with [Session.Post].
type Session struct {
	client   *Client
	onPrompt func(context.Context, string) (string, error)
	onStop   func(context.Context, string, bool) string
	describe Describer
	onMode   func(string)
	onClose  func()
	size     int
	offered  []Mode
	// runs is the context runs start under: a run outlives the prompt
	// that started it, parked until the next one. Close ends it.
	runs context.Context
	stop context.CancelFunc

	// What follows belongs to whoever holds the session (see own): a
	// prompt, posted work or Close, one at a time.
	conv     *conversation.Conversation
	commands *command.Registry
	notes    string // shown at the next prompt, once
	lastErr  string // the latest error the run reported
	done     bool   // closed, or unable to go on
	live     bool   // the editor has the session's id

	// modes orders mode changes, from the editor and from the host: the
	// mode reported is the one applied.
	modes sync.Mutex

	// state is what other goroutines read while a prompt runs.
	state     sync.Mutex
	free      *sync.Cond // on state: the session was let go
	held      bool       // a prompt, posted work or Close has the session
	prompting bool       // a prompt has been taken and not yet answered
	mode      string
	cancel    context.CancelFunc    // stops the prompt taken, waiting or running; nil when none is
	deferred  []func()              // posted work waiting for the prompt to end
	announced map[string]*sync.Once // the tool calls the editor was told of, still open
	planned   map[string]bool       // calls held back as plans, still open
	planShown bool                  // the editor shows a plan with steps
}

// NewSession returns a session on opts.Agent, subscribed to its events.
func NewSession(opts SessionOptions) (*Session, error) {
	if opts.Client == nil || opts.Agent == nil {
		return nil, errors.New("acp: Client and Agent are required")
	}
	s := &Session{
		client: opts.Client, onPrompt: opts.OnPrompt, onStop: opts.OnStop, describe: opts.Describe,
		onMode: opts.OnMode, onClose: opts.OnClose, size: opts.ContextSize, offered: opts.Modes,
		notes: opts.Notes, mode: opts.Mode, announced: map[string]*sync.Once{}, planned: map[string]bool{},
	}
	s.free = sync.NewCond(&s.state)
	if len(s.offered) > 0 && !s.hasMode(s.mode) {
		return nil, fmt.Errorf("acp: mode %q is not one of the session's modes", s.mode)
	}
	var err error
	if s.conv, err = conversation.New(opts.Agent, opts.SystemPrompt); err != nil {
		return nil, fmt.Errorf("acp: %w", err)
	}
	s.runs, s.stop = context.WithCancel(context.Background())
	return s, nil
}

// prompt runs one turn: the person's message, or a slash command, and
// what the agent does until it stops for the person again. The turn
// ends early when the editor cancels it or hangs up.
func (s *Session) prompt(ctx context.Context, blocks []ContentBlock) (StopReason, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.state.Lock()
	if s.prompting {
		s.state.Unlock()
		return "", &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: "a prompt is already running in this session"}
	}
	// Cancellable from here: a cancel may come while the prompt waits.
	s.prompting, s.cancel = true, cancel
	s.state.Unlock()
	defer func() {
		s.state.Lock()
		s.prompting, s.cancel = false, nil
		s.state.Unlock()
	}()
	// Posted work, such as the commands' announcement, is waited for.
	if !s.own(ctx) {
		return Cancelled, nil
	}
	defer s.release()
	switch {
	case s.done:
		return "", errors.New("the session has ended")
	case ctx.Err() != nil:
		return Cancelled, nil
	}
	text := promptText(blocks)
	images, err := promptImages(blocks)
	switch {
	case err != nil:
		return "", invalid("%v", err)
	case text == "" && len(images) == 0:
		return "", invalid("the prompt has no text")
	}

	// A run that ended since the last prompt is noticed before this one.
	s.conv.CatchUp()
	s.conv.PersonSpoke()
	s.lastErr = ""
	if s.notes != "" {
		s.Display(s.notes)
		s.notes = ""
	}
	if err := s.take(ctx, text, images); err != nil {
		s.Display("error: " + err.Error())
		return EndTurn, nil
	}
	defer s.settleRest()
	return s.pump(ctx)
}

// take hands the person's text to a slash command or to the agent. A
// slash nobody registered is the agent's to read: a path starts with one.
// A command takes text only: images sent with one are not used, and said so.
func (s *Session) take(ctx context.Context, text string, images []llm.Image) error {
	if s.commands != nil {
		matched, err := s.commands.Dispatch(ctx, s, text)
		if matched && !errors.Is(err, command.ErrUnknownCommand) {
			if len(images) > 0 {
				s.Display(fmt.Sprintf("(%d image(s) not sent: a command takes text only)", len(images)))
			}
			return err
		}
	}
	return s.send(ctx, text, images)
}

// pump shows the run's events until the agent stops for the person,
// and says why it stopped.
func (s *Session) pump(ctx context.Context) (StopReason, error) {
	reason, failure := EndTurn, error(nil)
	for s.conv.Phase() == conversation.Running {
		select {
		case <-ctx.Done(): // cancelled, or the editor is gone
			s.conv.Stop()
			return Cancelled, nil
		case ev := <-s.conv.Events():
			s.conv.Observe(ev)
			switch e := ev.(type) {
			case event.AgentWaiting:
				reason, failure = EndTurn, nil
				s.again(ctx, s.conv.LastAnswer())
			case event.AgentDone:
				if reason, failure = s.ended(e); e.Success {
					s.again(ctx, e.FinalText)
				}
			default:
				s.show(ev)
			}
		}
	}
	return reason, failure
}

// ended says why a finished run stopped. A cancelled one is not an
// error: the editor asked for it.
func (s *Session) ended(done event.AgentDone) (StopReason, error) {
	switch {
	case done.Reason == event.EndAborted || errors.Is(done.Err, kit.ErrAborted):
		return Cancelled, nil
	case done.Reason == event.EndMaxTurns:
		return MaxTurnRequests, nil
	case done.Reason == event.EndTruncated:
		return MaxTokens, nil
	case done.Success:
		return EndTurn, nil
	case done.Err != nil:
		return "", done.Err
	}
	return "", errors.New(cmp.Or(s.lastErr, "the run failed"))
}

// again lets OnStop send the agent back to work, and says so.
func (s *Session) again(ctx context.Context, answer string) {
	if s.onStop == nil {
		return
	}
	// The hook runs under the turn; the run it starts outlives it.
	sent, err := s.conv.Continue(s.runs, func(_ context.Context, answer string, active bool) string {
		return s.onStop(ctx, answer, active)
	}, answer)
	if sent != "" {
		s.Display(conversation.ContinueNote(sent))
	}
	if err != nil {
		s.Display("error: " + err.Error())
	}
}

// show tells the editor of one event.
func (s *Session) show(ev event.Event) {
	switch e := ev.(type) {
	case event.AgentToken:
		if e.Text != "" {
			s.client.update(chunkUpdate{SessionUpdate: updateMessage, Content: textBlock(e.Text)})
		}
	case event.AgentThought:
		if e.Text != "" {
			s.client.update(chunkUpdate{SessionUpdate: updateThought, Content: textBlock(e.Text)})
		}
	case event.AgentToolCall:
		// A plan is not a tool call: the editor is sent it once it is set.
		if s.describe.view(e.Name, e.Args).Plan != nil {
			s.state.Lock()
			s.planned[e.CallID] = true
			s.state.Unlock()
			return
		}
		s.announce(s.describe.call(e.CallID, e.Name, e.Args))
	case event.AgentToolResult:
		if s.endPlan(e) {
			return
		}
		status, out := statusCompleted, e.Output
		if e.IsError {
			status = statusFailed
		}
		if len(out) > maxOutput {
			out = strings.ToValidUTF8(out[:maxOutput], "") + "\n[cut: the agent has the rest]"
		}
		s.settle(e.CallID, status, out)
	case event.AgentError:
		s.lastErr = e.Err
	case event.AgentTurnUsage:
		if s.size > 0 {
			s.client.update(usageUpdate{SessionUpdate: updateUsage, Used: e.PromptTokens + e.CompletionTokens, Size: s.size})
		}
	}
}

// endPlan ends a call held back as a plan, and reports whether e was
// one. A plan that took is sent, from the arguments the call was given at
// the end; one that failed is shown as the failed call it is.
func (s *Session) endPlan(e event.AgentToolResult) bool {
	s.state.Lock()
	planned := s.planned[e.CallID]
	delete(s.planned, e.CallID)
	s.state.Unlock()
	if !planned {
		return false
	}
	if plan := s.describe.view(e.Name, e.Args).Plan; plan != nil && !e.IsError {
		s.planShown = len(plan) > 0
		s.client.update(planUpdate{SessionUpdate: updatePlan, Entries: plan})
		// A permission question announced it: that announcement is closed too.
		s.settle(e.CallID, statusCompleted, "")
		return true
	}
	s.announce(s.describe.call(e.CallID, e.Name, e.Args))
	return false
}

// announce tells the editor a tool call has started, once: its event
// and the question about it come in either order, and the second waits
// for the first to be sent. A call without an id is not shown.
func (s *Session) announce(tc toolCall) {
	if tc.ToolCallID == "" {
		return
	}
	s.state.Lock()
	once := s.announced[tc.ToolCallID]
	if once == nil {
		once = new(sync.Once)
		s.announced[tc.ToolCallID] = once
	}
	s.state.Unlock()
	once.Do(func() { s.client.update(toolUpdate{SessionUpdate: updateToolCall, toolCall: tc}) })
}

// settle tells the editor how a call it was told of ended, once.
func (s *Session) settle(id, status, output string) {
	s.state.Lock()
	_, known := s.announced[id]
	delete(s.announced, id)
	s.state.Unlock()
	if !known {
		return
	}
	tc := toolCall{ToolCallID: id, Status: status}
	if output != "" {
		tc.Content = []toolContent{{Type: "content", Content: textBlock(output)}}
	}
	s.client.update(toolUpdate{SessionUpdate: updateToolDone, toolCall: tc})
}

// settleRest ends the calls a run left open, such as one it failed in
// the middle of: the editor would show them working for ever.
func (s *Session) settleRest() {
	s.state.Lock()
	open := slices.Collect(maps.Keys(s.announced))
	s.planned = map[string]bool{} // a plan call with no end shows nothing
	s.state.Unlock()
	for _, id := range open {
		s.settle(id, statusFailed, "")
	}
}

// The answers a permission request offers.
const (
	optionAllow  = "allow"
	optionAlways = "always"
	optionReject = "reject"
)

// Ask puts a tool call to the person in the editor. It is the session's
// [permission.Asker]. Anything but a clear yes refuses the call.
func (s *Session) Ask(ctx context.Context, req permission.Request) (permission.Decision, error) {
	// A call nobody numbered still needs an id the editor can answer under.
	tc := s.describe.call(cmp.Or(req.CallID, "ask_"+rand.Text()), req.Tool, req.Args)
	s.announce(tc)
	// A diff from the arguments shows the change better than its text.
	if req.Preview != "" && len(tc.Content) == 0 {
		tc.Content = append(tc.Content, toolContent{Type: "content", Content: textBlock("```diff\n" + req.Preview + "\n```")})
	}
	if req.Reason != "" {
		tc.Content = append(tc.Content, toolContent{Type: "content", Content: textBlock(req.Reason)})
	}
	raw, err := s.client.conn.Call(ctx, "session/request_permission", permissionParams{
		SessionID: s.client.sessionID, ToolCall: tc,
		Options: []permissionOption{
			{OptionID: optionAllow, Name: "Allow", Kind: "allow_once"},
			{OptionID: optionAlways, Name: "Always allow", Kind: "allow_always"},
			{OptionID: optionReject, Name: "Reject", Kind: "reject_once"},
		},
	})
	var res permissionResult
	if err == nil {
		err = json.Unmarshal(raw, &res)
	}
	if err == nil && res.Outcome.Outcome == "selected" {
		switch res.Outcome.OptionID {
		case optionAllow:
			return permission.Allow, nil
		case optionAlways:
			return permission.AllowAlways, nil
		}
	}
	// A call that does not run reports no result: the editor is told here.
	s.settle(tc.ToolCallID, statusFailed, "")
	if err != nil {
		return permission.Deny, fmt.Errorf("acp: asking the editor: %w", err)
	}
	return permission.Deny, nil
}

// Display shows text in the editor without involving the model. It
// implements [command.Session]. Several lines keep their layout.
func (s *Session) Display(text string) {
	if strings.Contains(text, "\n") {
		text = "```\n" + text + "\n```"
	}
	s.client.update(chunkUpdate{SessionUpdate: updateMessage, Content: textBlock(text + "\n\n")})
}

// SubmitPrompt sends text to the agent as the person's message: a new
// run, or a reply to a parked one. It implements [command.Session], for
// use inside a prompt.
func (s *Session) SubmitPrompt(ctx context.Context, text string) error { return s.send(ctx, text, nil) }

// send gives the person's text and images to the agent, through the
// prompt hook.
func (s *Session) send(ctx context.Context, text string, images []llm.Image) error {
	if s.onPrompt != nil {
		var err error
		if text, err = s.onPrompt(ctx, text); err != nil {
			return err
		}
	}
	return s.conv.Send(s.runs, text, images...)
}

// Clear forgets the conversation, stopping any run first.
func (s *Session) Clear() {
	s.conv.Clear()
	// The list went with the conversation: the editor's plan goes too.
	if s.planShown {
		s.planShown = false
		s.client.update(planUpdate{SessionUpdate: updatePlan, Entries: []PlanEntry{}})
	}
}

// Quit ends the session for good: later prompts are refused. A host
// calls it when the session cannot go on.
func (s *Session) Quit() { s.done = true }

// Swap makes next the session's agent and keeps the conversation. A
// command uses it after rebuilding the agent with different tools. The
// caller closes the previous agent once Swap returns.
func (s *Session) Swap(next *kit.Agent, systemPrompt string) error {
	if err := s.conv.Swap(next, systemPrompt); err != nil {
		return fmt.Errorf("acp: %w", err)
	}
	return nil
}

// SetCommands replaces the slash commands and tells the editor. Nil
// means none.
func (s *Session) SetCommands(commands *command.Registry) {
	s.commands = commands
	if s.live {
		s.announceCommands()
	}
}

// goLive is called once the editor knows the session's id: an update
// sent before would name a session it has not heard of.
func (s *Session) goLive() {
	s.live = true
	s.announceCommands()
}

// announceCommands tells the editor which slash commands there are.
func (s *Session) announceCommands() {
	list := []availableCommand{}
	if s.commands != nil {
		for _, c := range s.commands.List() {
			def := c.Definition()
			list = append(list, availableCommand{Name: def.Name, Description: def.Description})
		}
	}
	s.client.update(commandsUpdate{SessionUpdate: updateCommands, AvailableCommands: list})
}

// hasMode reports whether id is one of the session's modes.
func (s *Session) hasMode(id string) bool {
	return slices.ContainsFunc(s.offered, func(m Mode) bool { return m.ID == id })
}

// switchMode applies a mode and records it, as one step among mode
// changes; the caller holds modes. It reports whether id is a mode.
func (s *Session) switchMode(id string) bool {
	if !s.hasMode(id) {
		return false
	}
	if s.onMode != nil {
		s.onMode(id)
	}
	s.state.Lock()
	s.mode = id
	s.state.Unlock()
	return true
}

// SetMode switches the mode from the host's side, such as from a slash
// command: it is applied through OnMode and the editor is told. An
// unknown mode is ignored.
func (s *Session) SetMode(id string) {
	s.modes.Lock()
	defer s.modes.Unlock()
	if !s.switchMode(id) {
		return
	}
	// Sent under the lock: the editor hears of changes in their order.
	s.client.update(modeUpdate{SessionUpdate: updateMode, CurrentModeID: id})
	s.client.update(configUpdate{SessionUpdate: updateConfig, ConfigOptions: s.configOptions()})
}

// chooseMode applies a mode the person chose in the editor.
func (s *Session) chooseMode(id string) error {
	s.modes.Lock()
	defer s.modes.Unlock()
	if !s.switchMode(id) {
		return invalid("no mode %q", id)
	}
	return nil
}

// modeState is the modes as session/new reports them, or nil for none.
func (s *Session) modeState() *modeState {
	if len(s.offered) == 0 {
		return nil
	}
	s.state.Lock()
	defer s.state.Unlock()
	return &modeState{CurrentModeID: s.mode, AvailableModes: s.offered}
}

// configOptions is the modes again, as the option editors now read.
func (s *Session) configOptions() []configOption {
	if len(s.offered) == 0 {
		return nil
	}
	s.state.Lock()
	defer s.state.Unlock()
	opt := configOption{ID: modeConfig, Name: "Mode", Category: "mode", Type: "select", CurrentValue: s.mode}
	for _, m := range s.offered {
		opt.Options = append(opt.Options, configChoice{Value: m.ID, Name: m.Name, Description: m.Description})
	}
	return []configOption{opt}
}

// Cancel stops the prompt in progress, if there is one. Its answer
// says it was cancelled. Any goroutine may call it.
func (s *Session) Cancel() {
	s.state.Lock()
	cancel := s.cancel
	s.state.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Post hands fn to the session, which runs it while no prompt is: now,
// or when the one in progress ends. A host uses it to rebuild the agent
// when its tools change. Any goroutine may call it.
func (s *Session) Post(fn func()) {
	s.state.Lock()
	s.deferred = append(s.deferred, fn)
	if s.held { // whoever holds the session runs it before letting go
		s.state.Unlock()
		return
	}
	s.held = true
	s.state.Unlock()
	s.release()
}

// own takes the session, waiting for whoever holds it. It reports
// false, the session not taken, when ctx ends during the wait.
func (s *Session) own(ctx context.Context) bool {
	stop := context.AfterFunc(ctx, func() {
		s.state.Lock()
		s.free.Broadcast() // the waiter looks at ctx again
		s.state.Unlock()
	})
	defer stop()
	s.state.Lock()
	defer s.state.Unlock()
	for s.held {
		if ctx.Err() != nil {
			return false
		}
		s.free.Wait()
	}
	s.held = true
	return true
}

// release ends the caller's hold on the session once no posted work is
// left: the check and the letting go are one step, so work posted
// meanwhile is run here or by its poster, never left over.
func (s *Session) release() {
	for {
		s.state.Lock()
		work := s.deferred
		s.deferred = nil
		if len(work) == 0 {
			s.held = false
			s.free.Broadcast()
			s.state.Unlock()
			return
		}
		s.state.Unlock()
		for _, fn := range work {
			if !s.done { // an ended session drops it
				fn()
			}
		}
	}
}

// Close ends the session: any run is stopped and the host's part
// released. Closing twice is harmless.
func (s *Session) Close() {
	s.Cancel()
	s.own(context.Background()) // never refused: nothing ends this wait early
	defer s.release()
	if s.conv == nil {
		return
	}
	s.done = true
	s.conv.Close()
	s.conv = nil
	s.stop()
	if s.onClose != nil {
		s.onClose()
	}
}

// promptImages decodes the images of a prompt. One that cannot be shown
// to a model is an error: the person meant it to be seen.
func promptImages(blocks []ContentBlock) ([]llm.Image, error) {
	var images []llm.Image
	for _, b := range blocks {
		if b.Type != "image" {
			continue
		}
		img, err := picture.New(b.Data)
		if err != nil {
			return nil, fmt.Errorf("an image (%s): %w", b.MimeType, err)
		}
		images = append(images, img)
	}
	return images, picture.Fits(images)
}

// promptText is the person's message as the agent reads it: the text,
// and what the editor attached, each under its address.
func promptText(blocks []ContentBlock) string {
	var parts []string
	for _, b := range blocks {
		switch {
		case b.Type == "text":
			parts = append(parts, b.Text)
		case b.Type == "resource_link":
			parts = append(parts, "["+cmp.Or(b.Name, b.URI)+"]("+b.URI+")")
		case b.Type == "resource" && b.Resource != nil && b.Resource.Text != "":
			parts = append(parts, "Attached: "+b.Resource.URI+"\n```\n"+b.Resource.Text+"\n```")
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}
