// Package nib assembles the base agent: the default set of kit blocks
// (skills, AGENTS.md, MCP, plugins, extensions) behind explicit options.
// [kit.New] stays the minimal constructor underneath.
package nib

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/a2a"
	"github.com/latebit-io/nib/kit/budget"
	"github.com/latebit-io/nib/kit/command"
	"github.com/latebit-io/nib/kit/compact"
	"github.com/latebit-io/nib/kit/contextfile"
	"github.com/latebit-io/nib/kit/editor"
	"github.com/latebit-io/nib/kit/elicit"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/internal/toolshell"
	"github.com/latebit-io/nib/kit/internal/userconfig"
	"github.com/latebit-io/nib/kit/mcp"
	"github.com/latebit-io/nib/kit/meter"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/pluginhooks"
	"github.com/latebit-io/nib/kit/pluginstore"
	"github.com/latebit-io/nib/kit/presence"
	"github.com/latebit-io/nib/kit/skill"
	"github.com/latebit-io/nib/kit/subagent"
	"github.com/latebit-io/nib/kit/truncation"
)

// Options selects what a session is assembled from. Only Dir is
// required; every other zero value leaves that part out or at its default.
type Options struct {
	// Dir is the session's working directory. Its repository root is
	// the project root that skills, AGENTS.md and .mcp.json load from.
	Dir string
	// SystemPrompt is the host's own prompt. Blocks append to it.
	SystemPrompt string
	// Toolset is what the host wires in itself. Its tools come first.
	Toolset kit.Toolset
	// MCP says where server definitions come from. An empty ProjectDir
	// means the project root; its servers still need the person's approval.
	MCP mcp.DiscoverOptions
	// MCPTokens are the person's sign-ins to HTTP servers. Nil means a
	// server that asks for one does not start.
	MCPTokens *mcp.TokenStore
	// A2A is the person's list of remote agents, from [a2a.LoadConfig].
	// Each one reached becomes a tool.
	A2A a2a.Config
	// Plugins are the installed plugins. Their skills load; a trusted
	// plugin's MCP servers, hooks and agents too. Nil means none.
	Plugins *pluginstore.Store
	// SessionID names the session to hooks.
	SessionID string
	// Transcript keeps a log of the session's tool calls for the hooks
	// ([pluginhooks.Dispatcher.SetTranscript]), in a file named by
	// SessionID. Leave it off where one assembly serves unrelated runs.
	Transcript bool
	// ProviderFor builds a provider for a subagent that names its own
	// model or effort. Nil means such a subagent cannot start.
	ProviderFor func(model, effort string) (llm.Provider, error)
	// Extensions are the compiled extensions the binary offers.
	Extensions *extension.Registry
	// Switches turns extensions on and off for this session.
	Switches extension.Switches
	// Limits tunes the run machinery. The zero value is the default.
	Limits Limits
	// Editor, when set, has the project's files open: the extensions'
	// file tools read and write text through it.
	Editor editor.Files
}

// Limits switches parts of the run machinery off and sets the budget.
type Limits struct {
	// NoTrimming sends tool output whole in every request: no cutting
	// of results already seen, no reduction of older ones.
	NoTrimming bool
	// TokenBudget ends the session's runs once this many tokens are
	// used. Zero or less means no budget.
	TokenBudget int
}

// Assembly is the base agent without a model: what a session runs
// with and the manifest that describes it. Close it when done.
type Assembly struct {
	// Root is the project root the blocks were loaded for.
	Root string
	// Toolset is every block's tools, hooks and commands, merged.
	Toolset kit.Toolset
	// SystemPrompt is the host's prompt followed by each block's text.
	SystemPrompt string
	// Plugins is the manifest, including what was refused and why.
	Plugins []kit.Plugin
	// Warnings are problems the session survives, such as a file that
	// could not be loaded. The host decides how to show them.
	Warnings []error
	// Permission is the session's gate. A frontend switches its mode and
	// sets who is asked ([permission.Gate.SetAsker]).
	Permission *permission.Gate
	// Hooks runs the trusted plugins' hooks. The tool-call hooks are in
	// Toolset; a frontend calls the rest (Prompt, Stop). Never nil-unsafe.
	Hooks *pluginhooks.Dispatcher

	presence *presence.Tracker // what the agent is doing, for the extensions' reporters
	env      extension.Env
	opts     Options       // as given: a plugin switched later is loaded from them
	ask      elicit.Asker  // who answers the servers, kept for a reconnect
	onChange func()        // the host's server watch, kept likewise
	styles   []OutputStyle // the plugins' output styles
	style    string        // the one the person chose, by name
	registry *extension.Registry
	running  map[string]extension.Extension // the extensions that are on, by name

	// What a switch leaves alone.
	meter     *meter.Provider  // between the agent and its model
	machinery kit.Toolset      // the run machinery's hooks; they run first
	trimmer   *compact.Trimmer // the session's, in machinery; nil when trimming is off
	base      kit.Toolset      // the host's tools
	prompt    string           // the host's prompt
	skills    skill.Result
	commands  []command.Command // the markdown slash commands
	plugins   installed
	started   string // what SessionStart hooks added for the model
	limits    Limits
	delegates []kit.Tool // the tools that start a subagent
	agentRows []kit.Plugin
	child     atomic.Pointer[child]
	files     []contextfile.File
	servers   mcp.Config
	session   *mcp.Session
	remote    *a2a.Session
}

// ExtensionState is one registered extension and whether it is on.
type ExtensionState struct {
	Name        string
	Description string
	On          bool
}

// Assemble loads every block for opts. A block that fails is recorded
// in [Assembly.Warnings] and left out; err is for what makes the
// session meaningless: no directory, or an extension name nobody registered.
func Assemble(ctx context.Context, opts Options) (*Assembly, error) {
	if opts.Dir == "" {
		return nil, errors.New("nib: Options.Dir is required")
	}
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("nib: %w", err)
	}
	// Checked first: a mistyped name must not cost a server start.
	if _, err := opts.Extensions.Select(opts.Switches); err != nil {
		return nil, fmt.Errorf("nib: %w", err)
	}
	root := ProjectRoot(dir)
	gate := permission.New()
	tracker := presence.New()
	watchQuestions(gate, tracker)
	a := &Assembly{
		Root:       root,
		Permission: gate,
		presence:   tracker,
		env:        extension.Env{Dir: dir, Root: root, Permission: gate, Editor: opts.Editor},
		meter:      meter.New(opts.Limits.TokenBudget),
		registry:   opts.Extensions,
		running:    map[string]extension.Extension{},
		base:       opts.Toolset,
		prompt:     opts.SystemPrompt,
		opts:       opts,
	}

	a.limits = opts.Limits
	a.trimmer = a.newTrimmer()
	a.machinery = machinery(a.meter, gate, a.trimmer)

	a.Hooks = pluginhooks.New(root, opts.SessionID, nil)
	tracker.Add(notifier(a.Hooks.Notification))
	a.loadPlugins()
	// The gate saw the model's arguments: ones a hook wrote go before it too.
	a.Hooks.SetJudge(gate.Hooks().BeforeToolCall)
	a.Hooks.SetAsker(func(ctx context.Context, c kit.BeforeToolCallInput, reason string) (bool, bool, error) {
		decision, asked, err := gate.Ask(ctx, permission.Request{Tool: c.Name, CallID: c.CallID, Args: c.Args, Reason: "a plugin's hook asks: " + reason})
		return decision != permission.Deny, asked, err
	})
	// The file is named by the session ID, which must be one file name.
	if id := opts.SessionID; opts.Transcript && id != "" && id != "." && id != ".." && filepath.Base(id) == id {
		dir, err := userconfig.CachePath("transcripts")
		a.warn(err)
		if err == nil {
			a.Hooks.SetTranscript(filepath.Join(dir, id+".jsonl"))
		}
	}
	a.files, err = contextfile.LoadChain(root, dir)
	a.warn(err)

	a.connect(ctx)
	// Resources are read, never changed.
	gate.Register(mcp.ListResourcesTool, permission.Unasked)
	gate.Register(mcp.ReadResourceTool, permission.Unasked)

	a.loadAgents()

	if _, err := a.Switch(ctx, opts.Switches); err != nil {
		return nil, errors.Join(fmt.Errorf("nib: %w", err), a.Close())
	}
	return a, nil
}

// connect starts the MCP servers and reaches the A2A agents it was given,
// recording each one left out. Both wait on the network, so they run at
// once: a slow agent card must not add to a slow server.
func (a *Assembly) connect(ctx context.Context) {
	remote := make(chan *a2a.Session, 1)
	go func() { remote <- a2a.Connect(ctx, a.opts.A2A) }()
	servers, err := a.discoverServers()
	a.warn(err)
	a.connectServers(ctx, servers)
	a.remote = <-remote
	for _, r := range a.remote.Refused {
		a.warn(fmt.Errorf("A2A agent %s not used: %w", r.Agent.Name, r.Err))
	}
	for _, f := range a.remote.Failed {
		a.warn(fmt.Errorf("A2A agent %s: %w", f.Agent.Name, f.Err))
	}
	a.Warnings = append(a.Warnings, a.remote.Warnings...)
}

// loadPlugins reads what the plugins that are on bring without starting
// anything: their skills, commands, hooks, output styles and language
// server lists. Called again when a plugin is switched.
func (a *Assembly) loadPlugins() {
	a.plugins = installed{}
	if store := a.opts.Plugins; store != nil {
		a.plugins = installed{active: store.ActivePlugins()}
		a.warn(a.plugins.untrustedNote())
	}
	a.env.ServerLists = a.plugins.serverLists()
	var errs []error
	a.styles, errs = loadStyles(a.plugins)
	a.Warnings = append(a.Warnings, errs...)
	// A style chosen before stays chosen while a plugin still offers it.
	if !slices.ContainsFunc(a.styles, func(s OutputStyle) bool { return s.Name == a.style }) {
		a.style = ""
	}
	var err error
	a.skills, err = skill.DiscoverWithPlugins(a.Root, a.plugins.skillSources(), a.plugins.trusted)
	a.warn(err)
	a.commands, errs = loadCommands(a.Root, a.plugins)
	a.Warnings = append(a.Warnings, errs...)
	sources, errs := pluginhooks.FromPlugins(a.opts.Plugins, a.plugins.active)
	a.Warnings = append(a.Warnings, errs...)
	a.Hooks.SetSources(sources)
}

// discoverServers reads the lists of MCP servers: the person's, the
// project's and the trusted plugins'. It starts none.
func (a *Assembly) discoverServers() (mcp.Config, error) {
	discover := a.opts.MCP
	if discover.ProjectDir == "" {
		discover.ProjectDir = a.Root
	}
	discover.Plugins = append(slices.Clone(discover.Plugins), a.plugins.mcpSources()...)
	return mcp.Discover(discover)
}

// sameServers reports whether two readings of the lists name the same
// servers, those to start and those refused.
func sameServers(a, b mcp.Config) bool {
	refused := func(x, y mcp.Refusal) bool { return reflect.DeepEqual(x.Server, y.Server) }
	return reflect.DeepEqual(a.Servers, b.Servers) && slices.EqualFunc(a.Refused, b.Refused, refused)
}

// connectServers starts the servers of a reading of the lists, recording
// each one left out.
func (a *Assembly) connectServers(ctx context.Context, servers mcp.Config) {
	a.servers = servers
	a.warnRefused()
	a.session = mcp.Connect(ctx, a.servers.Servers, mcp.ConnectOptions{Tokens: a.opts.MCPTokens})
	for _, f := range a.session.Failed {
		a.warn(fmt.Errorf("MCP server %s: %w", f.Server.Name, f.Err))
	}
	a.Warnings = append(a.Warnings, a.session.Warnings...)
	if a.ask != nil {
		a.session.SetAsker(a.ask)
	}
	if a.onChange != nil {
		a.session.Watch(a.onChange)
	}
}

// loadAgents reads the subagent definitions and builds the delegation
// tools from them. Called again when a plugin is switched.
func (a *Assembly) loadAgents() {
	defs, errs := subagent.Discover(a.Root, a.plugins.agentDirs())
	a.Warnings = append(a.Warnings, errs...)
	a.agentRows = nil
	a.delegation(defs, a.opts.ProviderFor)
}

// Installed lists the installed plugins, on or off, by ID.
func (a *Assembly) Installed() []pluginstore.InstalledPlugin {
	if a.opts.Plugins == nil {
		return nil
	}
	return a.opts.Plugins.List()
}

// SwitchPlugin turns an installed plugin on or off, for this session at
// once and for those after it. known is false when no plugin has the id.
// Toolset and SystemPrompt change: an agent built before must be rebuilt.
func (a *Assembly) SwitchPlugin(ctx context.Context, id string, on bool) (known bool, err error) {
	store := a.opts.Plugins
	if store == nil {
		return false, nil
	}
	p, ok := store.Get(id)
	if !ok || p.Enabled == on {
		return ok, nil
	}
	if err := store.SetEnabled(id, on); err != nil {
		return true, err
	}
	lists := a.env.ServerLists
	a.loadPlugins()
	// The plugins' language servers are read when an extension is built.
	if !slices.Equal(lists, a.env.ServerLists) {
		a.restartExtensions(ctx)
	}
	servers, err := a.discoverServers()
	// Said once: a file that stays broken is not a new problem at each switch.
	if err != nil && !slices.ContainsFunc(a.Warnings, func(w error) bool { return w.Error() == err.Error() }) {
		a.warn(err)
	}
	// Servers are restarted only when the lists changed: a restart costs
	// every server its state.
	if !sameServers(servers, a.servers) {
		// Closed first: a server kept on would otherwise run twice at once.
		a.warn(a.session.Close())
		a.connectServers(ctx, servers)
	}
	a.loadAgents()
	// A plugin that came on gets its session start, as its guidance may be
	// there. What one that went off said stays until the next session start.
	if on {
		a.started = strings.TrimSpace(a.started + "\n" + a.Hooks.SessionStartOf(ctx, id, "startup"))
	}
	a.compose()
	return true, nil
}

// machinery returns the hooks every run goes through: output trimming
// (unless trim is nil), truncation recovery and the permission gate. The
// budget needs no hook: the meter refuses the request itself.
func machinery(limit llm.OutputCapEscalator, gate *permission.Gate, trim *compact.Trimmer) kit.Toolset {
	sets := []kit.Toolset{{Hooks: truncation.Hooks(limit)}, {Hooks: gate.Hooks()}}
	if trim != nil {
		sets = append(sets, kit.Toolset{Hooks: trim.Hooks()})
	}
	return kit.Merge(sets...)
}

// newTrimmer returns a fresh output trimmer, or nil when trimming is off.
func (a *Assembly) newTrimmer() *compact.Trimmer {
	if a.limits.NoTrimming {
		return nil
	}
	// A skill's instructions arrive as a tool result and must stay whole.
	return compact.New(func(tool string) bool { return strings.HasPrefix(tool, skill.ToolNamePrefix) })
}

// Compact has the next request send the session's older tool output as
// a line each, freeing context. It reports false when trimming is off.
func (a *Assembly) Compact() bool {
	if a.trimmer == nil {
		return false
	}
	a.trimmer.Now()
	return true
}

// Switch turns extensions on and off to match switches, then rebuilds
// Toolset, SystemPrompt and Plugins. Skills, files and MCP servers are
// kept. An agent built before a change must be rebuilt with [Assembly.Agent].
func (a *Assembly) Switch(ctx context.Context, switches extension.Switches) (changed bool, err error) {
	specs, err := a.registry.Select(switches)
	if err != nil {
		return false, err
	}
	want := map[string]bool{}
	for _, spec := range specs {
		want[spec.Name] = true
		if _, on := a.running[spec.Name]; on {
			continue
		}
		if a.start(ctx, spec) {
			changed = true
		}
	}
	for name, ext := range a.running {
		if want[name] {
			continue
		}
		a.warn(closeExtensions([]extension.Extension{ext}))
		delete(a.running, name)
		changed = true
	}
	a.compose()
	return changed, nil
}

// start builds an extension from the Env as it is and keeps it running.
// One that cannot start is a warning, and false.
func (a *Assembly) start(ctx context.Context, spec extension.Spec) bool {
	ext, err := spec.New(ctx, a.env)
	if err == nil {
		if err = builtinOnly(ext.Toolset.Commands); err != nil {
			err = errors.Join(err, closeExtensions([]extension.Extension{ext}))
		}
	}
	if err != nil {
		a.warn(fmt.Errorf("extension %s: %w", spec.Name, err))
		return false
	}
	// Here, not in the factory: a worktree child builds the extension again
	// and must not report, nor release, the session's status.
	if ext.Reporter != nil {
		remove, closeExt := a.presence.Add(ext.Reporter), ext.Close
		ext.Close = func() error {
			remove()
			if closeExt == nil {
				return nil
			}
			return closeExt()
		}
	}
	a.running[spec.Name] = ext
	return true
}

// restartExtensions builds the running extensions again: each was built
// from an Env that has since changed.
func (a *Assembly) restartExtensions(ctx context.Context) {
	for _, spec := range a.registry.Specs() {
		old, on := a.running[spec.Name]
		if !on {
			continue
		}
		a.warn(closeExtensions([]extension.Extension{old}))
		delete(a.running, spec.Name)
		a.start(ctx, spec)
	}
}

// compose rebuilds what the host reads from the blocks as they are now.
func (a *Assembly) compose() {
	// Plugin hooks see a call once nib's own gate has let it through.
	sets := []kit.Toolset{a.machinery, {Hooks: a.Hooks.Hooks()}, a.base}
	prompt := []string{a.prompt}
	rows := describe(a.base, "")
	var on []childExtension
	for _, spec := range a.registry.Specs() {
		ext, running := a.running[spec.Name]
		desc := spec.Description
		if !running {
			desc = "(off) " + desc
		}
		rows = append(rows, kit.Plugin{Kind: kit.KindExtension, Name: spec.Name, Description: desc})
		if running {
			// A child's sets are these less the machinery: one place earlier.
			on = append(on, childExtension{spec: spec, prompt: ext.Prompt, set: len(sets) - 1})
			sets = append(sets, ext.Toolset)
			prompt = append(prompt, ext.Prompt)
			rows = append(rows, describe(ext.Toolset, "extension:"+spec.Name)...)
		}
	}
	// A server's own word on a tool decides whether the approve mode asks:
	// each is one the person chose to run. Set at every compose, from the
	// tools the toolset is built with: a server may change them mid-session.
	serverTools := a.session.Tools()
	for _, t := range serverTools {
		if hinted, ok := t.(mcp.ReadOnlyTool); ok {
			policy := permission.Asked
			if hinted.ReadOnly() {
				policy = permission.Unasked
			}
			a.Permission.Register(t.Definition().Function.Name, policy)
		}
	}
	sets = append(sets, kit.Toolset{Tools: a.skills.Tools, Commands: a.commands},
		kit.Toolset{Tools: serverTools, Commands: a.session.Commands()}, kit.Toolset{Tools: a.remote.Tools()})
	rows = append(rows, describe(kit.Toolset{Commands: a.commands}, "")...)
	rest := []string{contextfile.Prompt(a.files), a.session.Prompt()}

	// A subagent gets the session's tools, hooks and project text: not the
	// run machinery, which keeps state per run, nor the delegation tools.
	shared := newChild(slices.Clone(sets[1:]), on, nil)
	rest = append(rest, toolNotes(shared.merged.Tools))
	shared.rest = rest
	prompt = append(prompt, rest...)
	a.child.Store(shared)
	if a.started != "" {
		prompt = append(prompt, "## Session start\n\n"+a.started)
	}
	prompt = append(prompt, a.stylePrompt())
	sets = append(sets, kit.Toolset{Tools: a.delegates})
	a.Toolset = kit.Merge(sets...)
	// A skill's directives run as bash calls, through the gate and the hooks.
	a.Toolset.Tools = toolshell.Bind(a.Toolset.Tools, a.Toolset.Hooks)
	a.SystemPrompt = joinParts(prompt)
	a.Plugins = slices.Concat(rows, a.plugins.manifest(), a.agentRows, contextfile.Plugins(a.Root, a.files),
		skill.Plugins(a.skills), mcp.Plugins(a.servers, a.session), a2a.Plugins(a.remote))
}

// builtinOnly refuses a command that is not built in. An extension is
// compiled, and only a builtin's clash is an error that undoes a switch
// ([command.Registry.RegisterAll] skips the others).
func builtinOnly(cmds []command.Command) error {
	for _, c := range cmds {
		if def := c.Definition(); def.Source.Kind != command.SourceBuiltin {
			return fmt.Errorf("its command /%s is %s, not built in", def.Name, def.Source.Kind)
		}
	}
	return nil
}

// joinParts joins the prompt parts that are not empty.
func joinParts(parts []string) string {
	return strings.Join(slices.DeleteFunc(slices.Clone(parts), func(s string) bool { return s == "" }), "\n\n")
}

// toolNotes is the prompt section of the tools' own guidance, in tool
// order, or "" when none has any.
func toolNotes(tools []kit.Tool) string {
	var notes []string
	for _, t := range tools {
		for _, n := range kit.ToolPromptGuidelines(t) {
			if !slices.Contains(notes, n) {
				notes = append(notes, n)
			}
		}
	}
	if len(notes) == 0 {
		return ""
	}
	return "## Tool notes\n\n- " + strings.Join(notes, "\n- ")
}

// describe returns the manifest rows for a toolset's tools and slash
// commands. source, when set, says which block brought them.
func describe(set kit.Toolset, source string) []kit.Plugin {
	rows := make([]kit.Plugin, 0, len(set.Tools)+len(set.Commands))
	for _, t := range set.Tools {
		rows = append(rows, kit.DescribeTool(t))
	}
	for _, c := range set.Commands {
		rows = append(rows, kit.DescribeCommand(c))
	}
	if source != "" {
		for i := range rows {
			rows[i].Source = source
		}
	}
	return rows
}

// Extensions lists every registered extension, in registration order,
// with whether it is on. A frontend reads this, not the manifest text.
func (a *Assembly) Extensions() []ExtensionState {
	specs := a.registry.Specs()
	states := make([]ExtensionState, 0, len(specs))
	for _, spec := range specs {
		_, on := a.running[spec.Name]
		states = append(states, ExtensionState{Name: spec.Name, Description: spec.Description, On: on})
	}
	return states
}

// ProjectRoot returns the nearest ancestor of dir, or dir itself, that
// holds a .git entry. With none it returns dir: without a repository
// boundary, no parent directory is read.
func ProjectRoot(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir // only when the working directory is gone
	}
	for cur := abs; ; {
		// Any Lstat failure means this directory marks no repository.
		if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		cur = parent
	}
}

// warnRefused records the servers that will not start. Those waiting
// for approval share one warning: a person may never give it.
func (a *Assembly) warnRefused() {
	untrusted := 0
	for _, r := range a.servers.Refused {
		if errors.Is(r.Err, mcp.ErrUntrusted) {
			untrusted++
			continue
		}
		a.warn(fmt.Errorf("MCP server %s not started: %w", r.Server.Name, r.Err))
	}
	if untrusted > 0 {
		a.warn(fmt.Errorf("%d server(s) in %s not started: %w", untrusted, mcp.ProjectConfigName, mcp.ErrUntrusted))
	}
}

// warn records err unless it is nil.
func (a *Assembly) warn(err error) {
	if err != nil {
		a.Warnings = append(a.Warnings, err)
	}
}

// Agent returns the session's agent on provider. The Assembly still
// owns the blocks: close the agent first, then the Assembly. From the
// first one, the extensions' reporters are told what the agent does.
func (a *Assembly) Agent(provider llm.Provider) (*kit.Agent, error) {
	a.meter.Set(provider)
	agent, err := kit.New(kit.Config{Provider: a.meter, SystemPrompt: a.SystemPrompt, Toolset: a.Toolset})
	if err != nil {
		return nil, err
	}
	sub, err := agent.Subscribe(kit.SubscribeOptions{})
	if err != nil {
		agent.Close()
		return nil, fmt.Errorf("nib: watch the agent: %w", err)
	}
	// Ends when the agent closes, which closes the subscription; once a
	// newer agent is followed, the late events of this one count for nothing.
	observe := a.presence.Follow()
	go func() {
		for ev := range sub.Events() {
			observe(ev)
		}
	}()
	a.presence.Start()
	return agent, nil
}

// SetProvider switches the model for the session's agent, from its
// next request on. The conversation and the token count carry over.
func (a *Assembly) SetProvider(provider llm.Provider) { a.meter.Set(provider) }

// Usage returns the tokens the session has used.
func (a *Assembly) Usage() budget.Session { return a.meter.Usage() }

// SetAsker sets who answers the MCP servers' questions to the person.
// Without one, every question is answered as dismissed.
func (a *Assembly) SetAsker(ask elicit.Asker) {
	a.ask = watchForms(ask, a.presence)
	a.session.SetAsker(a.ask)
}

// WatchServers sets what is called, on a goroutine of its own, when an
// MCP server's tools or prompts changed. The host then calls
// [Assembly.Refresh] and rebuilds its agent when no run is active.
func (a *Assembly) WatchServers(onChange func()) {
	a.onChange = onChange
	a.session.Watch(onChange)
}

// Refresh rebuilds Toolset, SystemPrompt and Plugins from the blocks
// as they are now. An agent built before must be rebuilt.
func (a *Assembly) Refresh() { a.compose() }

// StartSession runs the SessionStart hooks; source says why, such as
// "startup". What they add joins the system prompt of agents built after.
func (a *Assembly) StartSession(ctx context.Context, source string) {
	if text := a.Hooks.SessionStart(ctx, source); text != a.started {
		a.started = text
		a.compose()
	}
}

// EndSession runs the SessionEnd hooks; reason says why, such as
// "other". The reporters are released first, a question being told
// finished, so no Notification hook runs after the plugins' cleanup.
func (a *Assembly) EndSession(ctx context.Context, reason string) {
	a.presence.Close()
	a.Hooks.SessionEnd(ctx, reason)
}

// Close releases every block. A second call does nothing.
func (a *Assembly) Close() error {
	// First: the reporters are told the agent is gone while all they
	// use, the plugin hooks included, still runs.
	a.presence.Close()
	a.Hooks.Close()
	errs := []error{closeExtensions(slices.Collect(maps.Values(a.running)))}
	clear(a.running)
	errs = append(errs, a.session.Close())
	a.session = nil
	errs = append(errs, a.remote.Close())
	return errors.Join(errs...)
}
