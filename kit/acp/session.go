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

// maxOutput bounds the tool output one update carries.
const maxOutput = 16 << 10

// SessionOptions configures a [Session]. Client and Agent are required.
type SessionOptions struct {
	// Client is the editor's side, from [OpenRequest].
	Client *Client
	// Agent is the agent the session talks to.
	Agent *kit.Agent
	// SystemPrompt is the agent's system prompt.
	SystemPrompt string
	// Notes is text shown before the first answer.
	Notes string
	// OnPrompt rewrites or refuses each prompt before the agent.
	OnPrompt func(ctx context.Context, text string) (string, error)
	// OnStop is called with the agent's finished answer.
	OnStop func(ctx context.Context, answer string, active bool) string
	// Describe says how each tool call is shown.
	Describe Describer
	// Modes are the choosable modes, Mode the starting one.
	Modes []Mode
	Mode  string
	// OnMode applies a mode the person chose in the editor.
	OnMode func(id string)
	// Options are further settings the editor can show.
	Options []Option
	// OnOption applies a value the person chose for an option.
	OnOption func(id, value string) error
	// ContextSize is the model's context window in tokens.
	ContextSize int
	// OnClose releases what the host holds for the session.
	OnClose func()
}

// Option is a setting the editor shows as choices.
type Option struct {
	// ID names the option to [SessionOptions.OnOption].
	ID string
	// Name is the option's label.
	Name string
	// Category is what the option sets, such as "model".
	Category string
	// Current is the chosen [Choice.Value].
	Current string
	// Choices are the values the option can take.
	Choices []Choice
}

// Choice is one value an [Option] can take.
type Choice struct {
	// Value is what [SessionOptions.OnOption] receives.
	Value string
	// Name is the choice's label.
	Name string
	// Description says more about the choice.
	Description string
}

// Session is one editor conversation with an agent.
type Session struct {
	client   *Client
	onPrompt func(context.Context, string) (string, error)
	onStop   func(context.Context, string, bool) string
	describe Describer
	onMode   func(string)
	onOption func(id, value string) error
	onClose  func()
	size     int
	offered  []Mode
	// runs is the runs' parent context; Close ends it.
	runs context.Context
	stop context.CancelFunc

	// What follows belongs to the session's holder (see own).
	conv     *conversation.Conversation
	commands *command.Registry
	notes    string // shown at the next prompt, once
	lastErr  string // the latest error the run reported
	done     bool   // closed, or unable to go on
	live     bool   // the editor has the session's id

	// modes orders mode changes from editor and host.
	modes sync.Mutex

	// state is what other goroutines read while a prompt runs.
	state     sync.Mutex
	free      *sync.Cond // on state: the session was let go
	held      bool       // a prompt, posted work or Close has the session
	prompting bool       // a prompt has been taken and not yet answered
	mode      string
	options   []Option
	cancel    context.CancelFunc // stops the current prompt; nil when there is none
	deferred  []func()           // posted work waiting for the prompt to end
	pumping   context.Context    // lives while a run's events are shown, or nil
	unpump    context.CancelFunc // ends pumping

	// marks carries requests to show all delivered events.
	marks chan chan struct{}

	// calls guards what follows, also while the editor is told.
	calls     sync.Mutex
	open      map[string]*openCall // the calls shown as running, by ID
	planned   map[string]bool      // calls held back as plans, still open
	planShown bool                 // the editor shows a plan with steps
}

// openCall is a call the editor shows as running.
type openCall struct {
	name    string
	args    string // as last asked about
	event   bool   // an event told of it, so one will end it
	early   bool   // its question may be ahead of its event
	waiting bool   // its question is open
	allowed bool   // the person allowed it
}

// NewSession returns a session on opts.Agent, subscribed to its events.
func NewSession(opts SessionOptions) (*Session, error) {
	if opts.Client == nil || opts.Agent == nil {
		return nil, errors.New("acp: Client and Agent are required")
	}
	s := &Session{
		client: opts.Client, onPrompt: opts.OnPrompt, onStop: opts.OnStop, describe: opts.Describe,
		onMode: opts.OnMode, onOption: opts.OnOption, onClose: opts.OnClose, size: opts.ContextSize, offered: opts.Modes,
		notes: opts.Notes, mode: opts.Mode, options: opts.Options,
		marks: make(chan chan struct{}), open: map[string]*openCall{}, planned: map[string]bool{},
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

// prompt runs one turn: a message or slash command.
func (s *Session) prompt(ctx context.Context, blocks []ContentBlock) (StopReason, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.state.Lock()
	if s.prompting {
		s.state.Unlock()
		return "", &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: "a prompt is already running in this session"}
	}
	// The prompt can be cancelled from here on.
	s.prompting, s.cancel = true, cancel
	s.free.Broadcast() // a waiting choice of option sees the prompt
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

	// Runs that ended since the last prompt are noticed.
	s.conv.CatchUp()
	s.conv.PersonSpoke()
	s.lastErr = ""
	if s.notes != "" {
		s.Display(s.notes)
		s.notes = ""
	}
	reason := EndTurn
	defer func() {
		s.stopPumping()
		s.settleRest(reason == Cancelled)
	}()
	if err := s.take(ctx, text, images); err != nil {
		if ctx.Err() != nil {
			reason = Cancelled
		}
		s.Display("error: " + err.Error())
		return reason, nil
	}
	reason, err = s.pump(ctx)
	if err == nil && ctx.Err() != nil {
		reason = Cancelled
	}
	if err != nil {
		// The failure is shown in the conversation too.
		s.Display("error: " + err.Error())
	}
	return reason, err
}

// take hands text to a slash command or agent.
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
	return s.send(ctx, text, images, s.startPumping)
}

// pump shows the run's events, returning why it stopped.
func (s *Session) pump(ctx context.Context) (StopReason, error) {
	reason, failure := EndTurn, error(nil)
	// handle takes an event the conversation has observed.
	handle := func(ev event.Event) {
		switch e := ev.(type) {
		case event.AgentWaiting:
			s.allShown()
			reason, failure = EndTurn, nil
			s.again(ctx, s.conv.LastAnswer())
		case event.AgentDone:
			s.allShown()
			if reason, failure = s.ended(e); e.Success {
				s.again(ctx, e.FinalText)
			}
		default:
			s.show(ev)
		}
	}
	s.startPumping()
	for s.conv.Phase() == conversation.Running {
		select {
		case <-ctx.Done(): // cancelled, or the editor is gone
			// Stop waits for the agent and its open questions.
			s.stopPumping()
			s.conv.Stop()
			return Cancelled, nil
		case mark := <-s.marks:
			s.conv.Drain(handle)
			close(mark)
		case ev := <-s.conv.Events():
			s.conv.Observe(ev)
			handle(ev)
		}
	}
	return reason, failure
}

// allShown notes that every event of a run was shown.
func (s *Session) allShown() {
	s.calls.Lock()
	defer s.calls.Unlock()
	for _, call := range s.open {
		call.early = false
	}
}

// startPumping has a prompt's questions wait for earlier events.
func (s *Session) startPumping() {
	s.state.Lock()
	defer s.state.Unlock()
	if s.pumping == nil {
		s.pumping, s.unpump = context.WithCancel(s.runs)
	}
}

// stopPumping releases the questions that wait.
func (s *Session) stopPumping() {
	s.state.Lock()
	defer s.state.Unlock()
	if s.pumping != nil {
		s.unpump()
		s.pumping = nil
	}
}

// catchUp shows the editor all earlier events, reporting success.
func (s *Session) catchUp(ctx context.Context) bool {
	s.state.Lock()
	pumping := s.pumping
	s.state.Unlock()
	if pumping == nil {
		return false
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(pumping, cancel)()
	if s.conv.Flush(ctx) != nil {
		return false
	}
	mark := make(chan struct{})
	select {
	case s.marks <- mark:
	case <-ctx.Done():
		return false
	}
	select {
	case <-mark:
		return true
	case <-ctx.Done():
		return false
	}
}

// ended says why a finished run stopped.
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

// again lets OnStop send the agent back to work.
func (s *Session) again(ctx context.Context, answer string) {
	if s.onStop == nil {
		return
	}
	// The hook uses the turn's context, the run s.runs.
	sent, err := s.conv.Continue(s.runs, func(_ context.Context, answer string, active bool) string {
		// The hook's questions do not wait for earlier events.
		s.stopPumping()
		defer s.startPumping()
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
		s.begin(e)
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
		s.calls.Lock()
		defer s.calls.Unlock()
		s.settle(e.CallID, status, out)
	case event.AgentError:
		s.lastErr = e.Err
	case event.AgentTurnUsage:
		if s.size > 0 {
			s.client.update(usageUpdate{SessionUpdate: updateUsage, Used: e.PromptTokens + e.CompletionTokens, Size: s.size})
		}
	}
}

// begin tells the editor of a call; plans are held.
func (s *Session) begin(e event.AgentToolCall) {
	plan := s.describe.view(e.Name, e.Args).Plan != nil
	tc := s.describe.call(e.CallID, e.Name, e.Args)
	s.calls.Lock()
	defer s.calls.Unlock()
	call := s.open[e.CallID]
	if call == nil || !call.early || call.name != e.Name {
		// An earlier call left open under this ID ends here.
		s.settleOpen(e.CallID, false)
		call = nil
	}
	switch {
	case plan:
		s.planned[e.CallID] = true
		return
	case e.CallID == "":
		return
	case call == nil:
		call = s.announce(tc)
	}
	call.event, call.early = true, false
}

// endPlan sends a held-back plan, reporting whether it did.
func (s *Session) endPlan(e event.AgentToolResult) bool {
	plan, tc := s.describe.view(e.Name, e.Args).Plan, s.describe.call(e.CallID, e.Name, e.Args)
	s.calls.Lock()
	defer s.calls.Unlock()
	if !s.planned[e.CallID] {
		return false
	}
	delete(s.planned, e.CallID)
	if plan != nil && !e.IsError {
		s.planShown = len(plan) > 0
		s.client.update(planUpdate{SessionUpdate: updatePlan, Entries: plan})
		// A permission question's announcement of the call is settled.
		s.settle(e.CallID, statusCompleted, "")
		return true
	}
	if e.CallID != "" && s.open[e.CallID] == nil {
		s.announce(tc)
	}
	return false
}

// announce tells the editor that tc started; calls is held.
func (s *Session) announce(tc toolCall) *openCall {
	call := &openCall{name: tc.Name}
	s.open[tc.ToolCallID] = call
	s.client.update(toolUpdate{SessionUpdate: updateToolCall, toolCall: tc})
	return call
}

// settle reports how an open call ended; calls is held.
func (s *Session) settle(id, status, output string) {
	if call := s.open[id]; call == nil || call.waiting {
		return // unknown, or another call's result
	}
	delete(s.open, id)
	tc := toolCall{ToolCallID: id, Status: status}
	if output != "" {
		tc.Content = []toolContent{textContent(output)}
	}
	s.client.update(toolUpdate{SessionUpdate: updateToolDone, toolCall: tc})
}

// settleOpen ends a call without its result; calls is held.
func (s *Session) settleOpen(id string, cancelled bool) {
	status := statusFailed
	// Only a question told of it, and it was allowed.
	if call := s.open[id]; call != nil && call.allowed && !call.event && !cancelled {
		status = statusCompleted
	}
	s.settle(id, status, "")
}

// settleRest ends the calls a prompt left open.
func (s *Session) settleRest(cancelled bool) {
	s.calls.Lock()
	defer s.calls.Unlock()
	s.planned = map[string]bool{} // a plan call with no end shows nothing
	for _, id := range slices.Collect(maps.Keys(s.open)) {
		s.settleOpen(id, cancelled)
	}
}

// The answers a permission request offers.
const (
	optionAllow  = "allow"
	optionAlways = "always"
	optionReject = "reject"
)

// question opens req's question; early: ahead of its call's event.
func (s *Session) question(req permission.Request, early bool) (toolCall, *openCall) {
	tc := s.describe.call(req.CallID, req.Tool, req.Args)
	s.calls.Lock()
	defer s.calls.Unlock()
	call := s.open[req.CallID]
	// The ID is missing, or another call's.
	if req.CallID == "" || call != nil && (call.name != req.Tool || call.waiting || !call.event && !call.early && call.args != req.Args) {
		tc.ToolCallID, call = "ask_"+rand.Text(), nil
	}
	if call == nil {
		call = s.announce(tc)
		call.early = early
	}
	call.waiting, call.args = true, req.Args
	return tc, call
}

// answered closes call's question; a refused call ends as failed.
func (s *Session) answered(id string, call *openCall, allowed bool) {
	s.calls.Lock()
	defer s.calls.Unlock()
	call.waiting, call.allowed = false, allowed
	// A new call may have taken the ID meanwhile.
	if !allowed && s.open[id] == call {
		s.settle(id, statusFailed, "")
	}
}

// Ask puts a tool call to the person.
func (s *Session) Ask(ctx context.Context, req permission.Request) (permission.Decision, error) {
	tc, call := s.question(req, !s.catchUp(ctx))
	decision, err := s.request(ctx, req, tc)
	s.answered(tc.ToolCallID, call, decision != permission.Deny)
	return decision, err
}

// request sends req's question about tc and reads the answer.
func (s *Session) request(ctx context.Context, req permission.Request, tc toolCall) (permission.Decision, error) {
	// The preview is added only without a diff.
	if len(tc.Content) > 0 {
		req.Preview = ""
	}
	tc.Content = append(tc.Content, about(req)...)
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
	if err != nil {
		return permission.Deny, fmt.Errorf("acp: asking the editor: %w", err)
	}
	return permission.Deny, nil
}

// Display shows text in the editor, bypassing the model.
func (s *Session) Display(text string) {
	if strings.Contains(text, "\n") {
		text = fenced("", text)
	}
	s.client.update(chunkUpdate{SessionUpdate: updateMessage, Content: textBlock(text + "\n\n")})
}

// SubmitPrompt sends the agent text as the person's message.
func (s *Session) SubmitPrompt(ctx context.Context, text string) error {
	return s.send(ctx, text, nil, func() {})
}

// send passes text through OnPrompt, calls ready, starts the agent.
func (s *Session) send(ctx context.Context, text string, images []llm.Image, ready func()) error {
	if s.onPrompt != nil {
		var err error
		if text, err = s.onPrompt(ctx, text); err != nil {
			return err
		}
	}
	ready()
	return s.conv.Send(s.runs, text, images...)
}

// Clear forgets the conversation, stopping any run first.
func (s *Session) Clear() {
	s.conv.Clear()
	s.calls.Lock()
	defer s.calls.Unlock()
	// The editor's plan is emptied too.
	if s.planShown {
		s.planShown = false
		s.client.update(planUpdate{SessionUpdate: updatePlan, Entries: []PlanEntry{}})
	}
}

// Quit ends the session; later prompts are refused.
func (s *Session) Quit() { s.done = true }

// Swap makes next the session's agent, keeping the conversation.
func (s *Session) Swap(next *kit.Agent, systemPrompt string) error {
	if err := s.conv.Swap(next, systemPrompt); err != nil {
		return fmt.Errorf("acp: %w", err)
	}
	return nil
}

// SetCommands replaces the slash commands and tells the editor.
func (s *Session) SetCommands(commands *command.Registry) {
	s.commands = commands
	if s.live {
		s.announceCommands()
	}
}

// goLive marks the session live and announces its commands.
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

// switchMode applies and records mode id; caller holds modes.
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

// SetMode switches the mode from the host's side.
func (s *Session) SetMode(id string) {
	s.modes.Lock()
	defer s.modes.Unlock()
	if !s.switchMode(id) {
		return
	}
	// The lock keeps the editor's mode updates in order.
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

// modeState returns the modes for session/new, or nil.
func (s *Session) modeState() *modeState {
	if len(s.offered) == 0 {
		return nil
	}
	s.state.Lock()
	defer s.state.Unlock()
	return &modeState{CurrentModeID: s.mode, AvailableModes: s.offered}
}

// configOptions is the modes and the host's options.
func (s *Session) configOptions() []configOption {
	s.state.Lock()
	defer s.state.Unlock()
	var list []configOption
	if len(s.offered) > 0 {
		opt := configOption{ID: modeConfig, Name: "Mode", Category: "mode", Type: "select", CurrentValue: s.mode}
		for _, m := range s.offered {
			opt.Options = append(opt.Options, configChoice{Value: m.ID, Name: m.Name, Description: m.Description})
		}
		list = append(list, opt)
	}
	for _, o := range s.options {
		opt := configOption{ID: o.ID, Name: o.Name, Category: o.Category, Type: "select", CurrentValue: o.Current, Options: []configChoice{}}
		for _, c := range o.Choices {
			opt.Options = append(opt.Options, configChoice(c))
		}
		list = append(list, opt)
	}
	return list
}

// SetOptions replaces the host's options; call it holding the session.
func (s *Session) SetOptions(options []Option) {
	// Holding modes orders this update with mode changes.
	s.modes.Lock()
	defer s.modes.Unlock()
	s.state.Lock()
	s.options = options
	s.state.Unlock()
	if s.live {
		s.client.update(configUpdate{SessionUpdate: updateConfig, ConfigOptions: s.configOptions()})
	}
}

// offers reports whether option id currently takes value.
func (s *Session) offers(id, value string) bool {
	s.state.Lock()
	defer s.state.Unlock()
	return slices.ContainsFunc(s.options, func(o Option) bool {
		return o.ID == id && slices.ContainsFunc(o.Choices, func(c Choice) bool { return c.Value == value })
	})
}

// chooseOption applies a value the person chose in the editor.
func (s *Session) chooseOption(ctx context.Context, id, value string) error {
	refused := invalid("no option %q takes the value %q", id, value)
	if !s.offers(id, value) || s.onOption == nil {
		return refused
	}
	switch taken, prompting := s.ownIdle(ctx); {
	case prompting:
		return invalid("a prompt is running: change %s when it ends", id)
	case !taken:
		return ctx.Err()
	}
	defer s.release()
	switch {
	case s.done:
		return errors.New("the session has ended")
	// The value is checked again once the session is held.
	case !s.offers(id, value):
		return refused
	}
	if err := s.onOption(id, value); err != nil {
		return invalid("%v", err)
	}
	return nil
}

// Cancel stops the prompt in progress, if any.
func (s *Session) Cancel() {
	s.state.Lock()
	cancel := s.cancel
	s.state.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Post runs fn while the session has no prompt.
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

// own takes the session unless ctx ends while waiting.
func (s *Session) own(ctx context.Context) bool {
	stop := context.AfterFunc(ctx, func() {
		s.state.Lock()
		s.free.Broadcast() // the waiter looks at ctx again
		s.state.Unlock()
	})
	defer stop()
	s.state.Lock()
	defer s.state.Unlock()
	for s.held && ctx.Err() == nil {
		s.free.Wait()
	}
	// An ended ctx gets no session, free or not.
	if ctx.Err() != nil {
		return false
	}
	s.held = true
	return true
}

// ownIdle takes the session unless a prompt has it.
func (s *Session) ownIdle(ctx context.Context) (taken, prompting bool) {
	stop := context.AfterFunc(ctx, func() {
		s.state.Lock()
		s.free.Broadcast()
		s.state.Unlock()
	})
	defer stop()
	s.state.Lock()
	defer s.state.Unlock()
	for s.held && !s.prompting && ctx.Err() == nil {
		s.free.Wait()
	}
	switch {
	case s.prompting:
		return false, true
	case ctx.Err() != nil:
		return false, false
	}
	s.held = true
	return true, false
}

// release runs posted work, then ends the caller's hold.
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

// Close ends the session and stops any run.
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

// promptImages decodes a prompt's images, failing on unshowable ones.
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

// promptText is the message text plus the editor's attachments.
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
