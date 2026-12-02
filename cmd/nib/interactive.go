package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/command"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/nib"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/repl"
)

// session is an interactive session's agent and the blocks behind it.
// Switching an extension replaces the agent and keeps the blocks.
type session struct {
	root     string              // the directory the session was started for
	resolved *llmconfig.Resolved // the model profile; /model changes its model
	provider llm.Provider
	switches extension.Switches
	assembly *nib.Assembly
	agent    *kit.Agent
	// setMode, when set, is how /approve switches the mode: a frontend
	// with a mode switch of its own keeps the two in step.
	setMode func(permission.Mode)
}

// frontend is what a session's commands need of whoever shows it: the
// REPL, or an editor over ACP.
type frontend interface {
	command.Session
	// Swap makes next the session's agent and keeps the conversation.
	Swap(next *kit.Agent, systemPrompt string) error
	// SetCommands replaces the slash commands.
	SetCommands(commands *command.Registry)
	// Quit ends a session that cannot go on.
	Quit()
	// Post runs fn while the agent is not working.
	Post(fn func())
}

// newSession assembles the blocks for root and an agent on them.
func newSession(ctx context.Context, root, prompt string, resolved *llmconfig.Resolved, provider llm.Provider, chosen choices) (*session, error) {
	s := &session{root: root, resolved: resolved, provider: provider, switches: chosen.switches}
	// A subagent's model follows /model: the profile is read when it starts.
	chosen.providerFor = providerFor(func() *llmconfig.Resolved { return s.resolved })
	assembly, err := assemble(ctx, root, prompt, chosen)
	if err != nil {
		return nil, err
	}
	assembly.StartSession(ctx, "startup")
	agent, err := assembly.Agent(provider)
	if err != nil {
		closeAssembly(assembly)
		return nil, err
	}
	s.assembly, s.agent = assembly, agent
	return s, nil
}

// attach makes f the session's frontend: given the commands, its own
// among them, and rebuilt when a server's tools change. It starts in
// the approve mode when the person chose it. The caller sets who is asked.
func (s *session) attach(f frontend, own []command.Command, approve bool) error {
	if approve {
		s.assembly.Permission.SetMode(permission.Approve)
	}
	ext := &extensionCommand{session: s, front: f, own: own}
	reg, err := ext.registry()
	if err != nil {
		return fmt.Errorf("command: %w", err)
	}
	f.SetCommands(reg)
	// One rebuild waits at a time; a burst of changes is followed once.
	var waiting atomic.Bool
	s.assembly.WatchServers(func() {
		if waiting.CompareAndSwap(false, true) {
			f.Post(func() {
				waiting.Store(false)
				ext.serversChanged()
			})
		}
	})
	return nil
}

// close stops the agent and the blocks it ran on. reason is what the
// SessionEnd hooks are told.
func (s *session) close(reason string) {
	s.agent.Close()
	s.assembly.Hooks.SessionEnd(context.Background(), reason)
	closeAssembly(s.assembly)
}

// endedByPerson is the SessionEnd reason for a session the person left.
const endedByPerson = "prompt_input_exit"

// runInteractive is the line-based session: the default when nib is
// started without a message. Ctrl-C cancels startCtx until started is
// called; from then on interrupt delivers it to the session.
func runInteractive(ctx, startCtx context.Context, started func(), root string, chosen choices, interrupt <-chan os.Signal) error {
	resolved, provider, err := newProvider(root)
	if err != nil {
		return err
	}
	chosen.session = newSessionID(time.Now(), "interactive")
	chosen.transcript = true
	s, err := newSession(startCtx, root, systemPrompt, resolved, provider, chosen)
	if err != nil {
		return setupErr("%v", err)
	}
	defer s.close(endedByPerson)
	// A cancelled start can still assemble, with every server failed.
	if startCtx.Err() != nil {
		return setupErr("interrupted during startup")
	}
	started()

	opts := repl.Options{
		Agent: s.agent, SystemPrompt: s.assembly.SystemPrompt,
		In: os.Stdin, Out: os.Stdout, Interrupt: interrupt,
	}
	// Bound whether or not a plugin listens now: one switched on later may.
	opts.OnPrompt, opts.OnStop = s.assembly.Hooks.Prompt, s.assembly.Hooks.Stop
	r, err := repl.New(opts)
	if err != nil {
		return setupErr("%v", err)
	}
	s.assembly.Permission.SetAsker(r.Ask)
	s.assembly.SetAsker(r.Elicit)
	if err := s.attach(r, repl.Commands(r), chosen.approve); err != nil {
		return setupErr("%v", err)
	}
	fmt.Fprintln(os.Stderr, "nib: /help lists commands; Ctrl-C stops a run, or leaves when nothing is running.")
	return r.Run(ctx)
}

// extensionCommand is /extension: it lists the extensions, or switches
// one for the rest of the session and gives the session a new agent.
type extensionCommand struct {
	session *session
	front   frontend
	own     []command.Command // the frontend's own commands
	noted   map[string]bool   // the problems already shown
}

// Definition implements [command.Command].
func (c *extensionCommand) Definition() command.Definition {
	def := builtin("extension", "List extensions and plugins, or switch one: /extension on|off <name>.")
	def.Aliases = []string{"ext"}
	return def
}

// registry returns the session's own commands, those of every extension
// that is on, and the file and server ones it does not leave out. It is
// built fresh each time: a command cannot be taken out of a registry.
func (c *extensionCommand) registry() (*command.Registry, error) {
	reg := command.NewRegistry()
	s := c.session
	commands := append(slices.Clone(c.own), c,
		handler{builtin("approve", "Ask before commands and file changes: /approve on|off."), s.approve},
		handler{builtin("model", "Show the model, or switch to another: /model <name>."), s.model},
		handler{builtin("usage", "Show the tokens this session has used."), s.usage},
		handler{builtin("compact", "Send older tool output as one line each from the next request, to free context."), s.compact},
		handler{builtin("output-style", "List the plugins' output styles, or answer in one: /output-style <name>|off."), c.outputStyle},
		command.NewHelp(reg))
	skipped, err := reg.RegisterAll(append(commands, s.assembly.Toolset.Commands...)...)
	if err != nil {
		return nil, err
	}
	c.note(skipped)
	return reg, nil
}

// outputStyle is /output-style: it lists the output styles the plugins
// offer, or has the session answer in one from the next message.
func (c *extensionCommand) outputStyle(sess command.Session, args string) error {
	s := c.session
	name := strings.TrimSpace(args)
	if name == "" {
		styles := s.assembly.OutputStyles()
		if len(styles) == 0 {
			sess.Display("No plugin offers an output style.")
			return nil
		}
		lines := make([]string, 0, len(styles))
		for _, st := range styles {
			state := "    "
			if st.InUse {
				state = "on  "
			}
			lines = append(lines, strings.TrimRight(fmt.Sprintf("  %s %s  %s", state, st.Name, st.Description), " "))
		}
		sess.Display(strings.Join(lines, "\n"))
		return nil
	}
	if name == "off" {
		name = ""
	}
	if err := s.assembly.SetOutputStyle(name); err != nil {
		return err
	}
	// The system prompt changed: the session needs an agent on the new one.
	if err := c.rebuild(); err != nil {
		return err
	}
	inUse := "no output style"
	for _, st := range s.assembly.OutputStyles() {
		if st.InUse {
			inUse = st.Name
			if st.Forced && st.Name != name {
				inUse += ", which its plugin asks for whenever it is on"
			}
		}
	}
	sess.Display("Answering in " + inUse + ". The conversation continues.")
	return nil
}

// note prints the problems the session has not shown yet: the registry
// is rebuilt on every switch, and a file's clash would repeat each time.
func (c *extensionCommand) note(problems []error) {
	if c.noted == nil {
		c.noted = map[string]bool{}
	}
	var fresh []error
	for _, p := range problems {
		if !c.noted[p.Error()] {
			c.noted[p.Error()] = true
			fresh = append(fresh, p)
		}
	}
	printWarnings(fresh, c.session.root)
}

// Handle implements [command.HandlerCommand].
func (c *extensionCommand) Handle(ctx context.Context, sess command.Session, args string) error {
	fields := strings.Fields(args)
	if len(fields) == 0 {
		sess.Display(c.list())
		return nil
	}
	if len(fields) != 2 || (fields[0] != "on" && fields[0] != "off") {
		return fmt.Errorf("usage: /extension on|off <name>")
	}
	state, name := fields[0], fields[1]
	// A name no compiled extension has may be a plugin's.
	if !slices.ContainsFunc(c.session.assembly.Extensions(), func(e nib.ExtensionState) bool { return e.Name == name }) {
		if isPlugin, err := c.switchPlugin(ctx, sess, name, state); isPlugin || err != nil {
			return err
		}
	}
	change := extension.Switches{Enable: []string{name}}
	if state == "off" {
		change = extension.Switches{Disable: []string{name}}
	}
	s := c.session
	isOn := func() bool {
		return slices.ContainsFunc(s.assembly.Extensions(), func(e nib.ExtensionState) bool { return e.Name == name && e.On })
	}
	want, was := state == "on", isOn()
	next := s.switches.Then(change)
	seen := len(s.assembly.Warnings)
	changed, err := s.assembly.Switch(ctx, next)
	if err != nil {
		return err
	}
	printWarnings(s.assembly.Warnings[seen:], s.root)
	// Changed can be another extension: a default that failed before can
	// start now, even when the one asked for does not.
	if changed {
		// Checked before anything else changes: a command that clashes with
		// one the session has must undo the switch, not half apply it.
		reg, err := c.registry()
		if err != nil {
			if _, undoErr := s.assembly.Switch(ctx, s.switches); undoErr != nil {
				err = errors.Join(err, undoErr)
			}
			return fmt.Errorf("%s stays as it was: %w", name, err)
		}
		if err := c.replaceAgent(reg); err != nil {
			return err
		}
	}
	if isOn() != want {
		// Only a start can fail; its warning was printed above.
		return fmt.Errorf("%s did not start, so it stays off", name)
	}
	s.switches = next
	if was == want {
		sess.Display(fmt.Sprintf("%s is already %s.", name, state))
		return nil
	}
	sess.Display(fmt.Sprintf("%s is now %s. The conversation continues.", name, state))
	return nil
}

// replaceAgent gives the session an agent built from the blocks as they
// are now, and the commands in reg; the conversation carries over. The
// old agent still holds the tools as they were.
func (c *extensionCommand) replaceAgent(reg *command.Registry) error {
	s := c.session
	agent, err := s.assembly.Agent(s.provider)
	if err == nil {
		err = c.front.Swap(agent, s.assembly.SystemPrompt)
	}
	if err != nil {
		// No agent matches the blocks any more; the session cannot go on.
		c.front.Quit()
		if agent != nil {
			agent.Close()
		}
		return err
	}
	s.agent.Close()
	s.agent = agent
	c.front.SetCommands(reg)
	return nil
}

// rebuild gives the session an agent on the assembly as it now is, after
// its tools, commands or prompt changed.
func (c *extensionCommand) rebuild() error {
	reg, err := c.registry()
	if err != nil {
		return err
	}
	return c.replaceAgent(reg)
}

// serversChanged follows an MCP server whose tools or prompts changed.
// It runs in the session's loop while the agent is not working.
func (c *extensionCommand) serversChanged() {
	c.session.assembly.Refresh()
	if err := c.rebuild(); err != nil {
		c.front.Display("error: an MCP server changed its tools and the session could not follow: " + err.Error())
		return
	}
	c.front.Display("(an MCP server changed its tools or prompts; the conversation continues)")
}

// list renders the extensions and whether each is on.
func (c *extensionCommand) list() string {
	var lines []string
	row := func(on bool, name, what string) {
		state := "off"
		if on {
			state = "on "
		}
		lines = append(lines, fmt.Sprintf("  %s  %s  %s", state, name, what))
	}
	for _, e := range c.session.assembly.Extensions() {
		row(e.On, e.Name, e.Description)
	}
	// Plugins are the extensions installed on demand: one list for both.
	for _, p := range c.session.assembly.Installed() {
		what := "plugin " + p.Version
		if !p.Trusted {
			what += ", not trusted: nib plugin trust " + p.ID
		}
		row(p.Enabled, p.ID, what)
	}
	if len(lines) == 0 {
		return "No extensions are available."
	}
	return strings.Join(lines, "\n")
}

// switchPlugin switches an installed plugin, reporting whether name is
// one: what it brings is there, or gone, from the next message on.
func (c *extensionCommand) switchPlugin(ctx context.Context, sess command.Session, name, state string) (bool, error) {
	s := c.session
	seen := len(s.assembly.Warnings)
	known, err := s.assembly.SwitchPlugin(ctx, name, state == "on")
	if !known || err != nil {
		return known, err
	}
	printWarnings(s.assembly.Warnings[seen:], s.root)
	if err := c.rebuild(); err != nil {
		return true, err
	}
	sess.Display(fmt.Sprintf("%s is a plugin, now %s. The conversation continues.", name, state))
	return true, nil
}

// handler is a slash command that is one function on the session.
type handler struct {
	def command.Definition
	run func(sess command.Session, args string) error
}

// Definition implements [command.Command].
func (h handler) Definition() command.Definition { return h.def }

// Handle implements [command.HandlerCommand].
func (h handler) Handle(_ context.Context, sess command.Session, args string) error {
	return h.run(sess, args)
}

// builtin describes one of nib's own commands.
func builtin(name, description string) command.Definition {
	return command.Definition{
		Name: name, Description: description,
		Source: command.Source{Kind: command.SourceBuiltin, Path: "cmd/nib"},
	}
}

// approve is /approve: it shows the permission mode, or switches it
// for the rest of the session.
func (s *session) approve(sess command.Session, args string) error {
	gate := s.assembly.Permission
	set := gate.SetMode
	if s.setMode != nil {
		set = s.setMode
	}
	switch strings.TrimSpace(args) {
	case "on":
		set(permission.Approve)
	case "off":
		set(permission.Autonomous)
	case "":
	default:
		return errors.New("usage: /approve on|off")
	}
	if gate.Mode() == permission.Approve {
		sess.Display("Approve mode: nib asks before each call that may change something.")
		return nil
	}
	sess.Display("Autonomous mode: nib acts without asking. The shell still refuses risky commands.")
	return nil
}

// model is /model: it shows the model in use, or switches to another
// model of the same provider from the next request on.
func (s *session) model(sess command.Session, args string) error {
	name := strings.TrimSpace(args)
	if name == "" {
		sess.Display("Model: " + s.resolved.DisplayModel())
		return nil
	}
	// A copy: a model the provider cannot build must leave the session as it is.
	next := *s.resolved
	next.Model = name
	provider := next.NewProvider()
	if provider == nil {
		return fmt.Errorf("no provider could be built for model %q", name)
	}
	s.assembly.SetProvider(provider)
	s.resolved, s.provider = &next, provider
	sess.Display("Model is now " + next.DisplayModel() + ". The conversation continues.")
	return nil
}

// usage is /usage: the tokens the session has used.
func (s *session) usage(sess command.Session, _ string) error {
	u := s.assembly.Usage()
	sess.Display(fmt.Sprintf("%d requests: %d input, %d cached, %d cache-write, %d output tokens.",
		u.Turns, u.TotalPromptTokens, u.TotalCachedTokens, u.TotalCacheWriteTokens, u.TotalCompletionTokens))
	return nil
}

// compact frees context: older tool output goes as a line from the next request.
func (s *session) compact(sess command.Session, _ string) error {
	if !s.assembly.Compact() {
		return errors.New("tool output trimming is off (" + envToolOutputCapDisabled + ")")
	}
	sess.Display("Older tool output goes as one line each from the next request.")
	return nil
}

// newProvider resolves the model profile for root and builds its
// provider, or says which credentials are missing.
func newProvider(root string) (*llmconfig.Resolved, llm.Provider, error) {
	resolved, err := nib.ResolveProvider(root)
	if err != nil {
		return nil, nil, setupErr("%v", err)
	}
	if err := resolved.Validate(); err != nil {
		return nil, nil, setupErr("%v", err)
	}
	if !resolved.HasProvider() {
		return nil, nil, setupErr("%w — %s", errNoCredentials, credentialHint(resolved, root))
	}
	provider := resolved.NewProvider()
	if provider == nil {
		return nil, nil, setupErr("provider construction failed for profile %q", resolved.Profile)
	}
	slog.Debug("provider resolved", "profile", resolved.Profile, "model", resolved.Model)
	return resolved, provider, nil
}
