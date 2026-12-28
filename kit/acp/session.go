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
	cancel    context.CancelFunc    // stops the current prompt; nil when there is none
	deferred  []func()              // posted work waiting for the prompt to end
	announced map[string]*sync.Once // the tool calls the editor was told of, still open
	planned   map[string]bool       // calls held back as plans, still open
	planShown bool                  // the editor shows a plan with steps

	// results is held while a call's result is sent.
	results sync.Mutex
	asked   map[string]bool // the calls with an open question, by ID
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
		announced: map[string]*sync.Once{}, planned: map[string]bool{}, asked: map[string]bool{},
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
	if err := s.take(ctx, text, images); err != nil {
		s.Display("error: " + err.Error())
		return EndTurn, nil
	}
	defer s.settleRest()
	reason, err := s.pump(ctx)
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
	return s.send(ctx, text, images)
}

// pump shows the run's events, returning why it stopped.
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
		// A plan call is held back, not announced.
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

// endPlan sends a held-back plan, reporting whether it did.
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
		// A permission question's announcement of the call is settled.
		s.settle(e.CallID, statusCompleted, "")
		return true
	}
	s.announce(s.describe.call(e.CallID, e.Name, e.Args))
	return false
}

// announce tells the editor, once, that a call started.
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

// settle reports once how an announced call ended.
func (s *Session) settle(id, status, output string) {
	s.results.Lock()
	defer s.results.Unlock()
	if s.asked[id] {
		return // the result of an earlier call with this ID
	}
	s.state.Lock()
	_, known := s.announced[id]
	delete(s.announced, id)
	s.state.Unlock()
	if !known {
		return
	}
	tc := toolCall{ToolCallID: id, Status: status}
	if output != "" {
		tc.Content = []toolContent{textContent(output)}
	}
	s.client.update(toolUpdate{SessionUpdate: updateToolDone, toolCall: tc})
}

// settleRest ends the calls a run left open.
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

// openQuestion holds back results for the returned, possibly new, ID.
func (s *Session) openQuestion(id string) string {
	s.results.Lock()
	defer s.results.Unlock()
	if id == "" || s.asked[id] {
		id = "ask_" + rand.Text()
	}
	s.asked[id] = true
	return id
}

// closeQuestion lets results for id through again.
func (s *Session) closeQuestion(id string) {
	s.results.Lock()
	defer s.results.Unlock()
	delete(s.asked, id)
}

// Ask puts a tool call to the person.
func (s *Session) Ask(ctx context.Context, req permission.Request) (permission.Decision, error) {
	tc := s.describe.call(req.CallID, req.Tool, req.Args)
	tc.ToolCallID = s.openQuestion(req.CallID)
	s.announce(tc)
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
	s.closeQuestion(tc.ToolCallID)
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
	// A refused call is settled as failed here.
	s.settle(tc.ToolCallID, statusFailed, "")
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
func (s *Session) SubmitPrompt(ctx context.Context, text string) error { return s.send(ctx, text, nil) }

// send hands the agent text and images via OnPrompt.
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
