// Package nib assembles the base agent from kit blocks.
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
	"github.com/latebit-io/nib/ai/llmconfig"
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

// Options selects what a session is assembled from.
type Options struct {
	// Dir is the session's working directory.
	Dir string
	// SystemPrompt is the host's own prompt. Blocks append to it.
	SystemPrompt string
	// Toolset is what the host wires in itself.
	Toolset kit.Toolset
	// MCP says where server definitions come from.
	MCP mcp.DiscoverOptions
	// MCPTokens are the person's sign-ins to HTTP servers.
	MCPTokens *mcp.TokenStore
	// A2A lists the person's remote agents, from [a2a.LoadConfig].
	A2A a2a.Config
	// Plugins is the store of installed plugins.
	Plugins *pluginstore.Store
	// SessionID names the session to hooks.
	SessionID string
	// Transcript logs the session's tool calls for the hooks.
	Transcript bool
	// ProviderFor builds the provider for a subagent's model and effort.
	ProviderFor func(model, effort string) (llm.Provider, error)
	// Extensions are the compiled extensions the binary offers.
	Extensions *extension.Registry
	// Switches turns extensions on and off for this session.
	Switches extension.Switches
	// Limits tunes the run machinery.
	Limits Limits
	// Editor, when set, has the project's files open.
	Editor editor.Files
}

// Limits switches run machinery off and sets the budget.
type Limits struct {
	// NoTrimming sends tool output whole in every request.
	NoTrimming bool
	// TokenBudget ends the session's runs after this many tokens.
	TokenBudget int
}

// Assembly is the base agent without a model.
type Assembly struct {
	// Root is the project root the blocks were loaded for.
	Root string
	// Toolset is every block's tools, hooks and commands, merged.
	Toolset kit.Toolset
	// SystemPrompt is the host's prompt followed by each block's text.
	SystemPrompt string
	// Plugins is the manifest, including what was refused and why.
	Plugins []kit.Plugin
	// Warnings are problems the session survives.
	Warnings []error
	// Permission is the session's gate.
	Permission *permission.Gate
	// Hooks runs the trusted plugins' hooks.
	Hooks *pluginhooks.Dispatcher

	presence *presence.Tracker // what the agent is doing, for the extensions' reporters
	env      extension.Env
	opts     Options       // the options as given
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

// Assemble loads every block for opts.
func Assemble(ctx context.Context, opts Options) (*Assembly, error) {
	if opts.Dir == "" {
		return nil, errors.New("nib: Options.Dir is required")
	}
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, fmt.Errorf("nib: %w", err)
	}
	// Extension names are checked before anything starts.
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

	llm, _ := llmconfig.Resolve(dir)
	a.warn(llm.Untrusted())
	a.Hooks = pluginhooks.New(root, opts.SessionID, nil)
	tracker.Add(notifier(a.Hooks.Notification))
	a.loadPlugins()
	// Arguments a hook wrote go before the gate too.
	a.Hooks.SetJudge(gate.Hooks().BeforeToolCall)
	a.Hooks.SetAsker(func(ctx context.Context, c kit.BeforeToolCallInput, reason string) (bool, bool, error) {
		decision, asked, err := gate.Ask(ctx, permission.Request{Tool: c.Name, CallID: c.CallID, Args: c.Args, Reason: "a plugin's hook asks: " + reason})
		return decision != permission.Deny, asked, err
	})
	// The session ID, one file name, names the transcript.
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

// connect starts MCP servers and reaches A2A agents concurrently.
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

// loadPlugins reads what enabled plugins bring, starting nothing.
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
	// Clears the chosen style when no plugin offers it.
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

// discoverServers reads the MCP server lists without starting any.
func (a *Assembly) discoverServers() (mcp.Config, error) {
	discover := a.opts.MCP
	if discover.ProjectDir == "" {
		discover.ProjectDir = a.Root
	}
	discover.Plugins = append(slices.Clone(discover.Plugins), a.plugins.mcpSources()...)
	return mcp.Discover(discover)
}

// sameServers reports whether two readings name the same servers.
func sameServers(a, b mcp.Config) bool {
	refused := func(x, y mcp.Refusal) bool { return reflect.DeepEqual(x.Server, y.Server) }
	return reflect.DeepEqual(a.Servers, b.Servers) && slices.EqualFunc(a.Refused, b.Refused, refused)
}

// connectServers starts servers, recording each one left out.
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

// loadAgents reads subagent definitions and builds their delegation tools.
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

// SwitchPlugin turns an installed plugin on or off.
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
	// Extensions restart when the plugins' language server lists changed.
	if !slices.Equal(lists, a.env.ServerLists) {
		a.restartExtensions(ctx)
	}
	servers, err := a.discoverServers()
	// A warning already recorded is not repeated.
	if err != nil && !slices.ContainsFunc(a.Warnings, func(w error) bool { return w.Error() == err.Error() }) {
		a.warn(err)
	}
	// Servers restart only when the lists changed.
	if !sameServers(servers, a.servers) {
		// Closes the running servers before starting the new list.
		a.warn(a.session.Close())
		a.connectServers(ctx, servers)
	}
	a.loadAgents()
	// A plugin switched on gets its session-start hooks run.
	if on {
		a.started = strings.TrimSpace(a.started + "\n" + a.Hooks.SessionStartOf(ctx, id, "startup"))
	}
	a.compose()
	return true, nil
}

// machinery returns run hooks: trimming, truncation recovery, permission gate.
func machinery(limit llm.OutputCapEscalator, gate *permission.Gate, trim *compact.Trimmer) kit.Toolset {
	sets := []kit.Toolset{{Hooks: truncation.Hooks(limit)}, {Hooks: gate.Hooks()}}
	if trim != nil {
		sets = append(sets, kit.Toolset{Hooks: trim.Hooks()})
	}
	return kit.Merge(sets...)
}

// newTrimmer returns a fresh output trimmer; nil with NoTrimming.
func (a *Assembly) newTrimmer() *compact.Trimmer {
	if a.limits.NoTrimming {
		return nil
	}
	// Skill tool results are never trimmed.
	return compact.New(func(tool string) bool { return strings.HasPrefix(tool, skill.ToolNamePrefix) })
}

// Compact shrinks older tool output to one line each.
func (a *Assembly) Compact() bool {
	if a.trimmer == nil {
		return false
	}
	a.trimmer.Now()
	return true
}

// Switch turns extensions on and off to match switches.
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

// start builds an extension, keeps it and reports success.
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
	// The extension's reporter joins presence; Close removes it.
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

// restartExtensions rebuilds the running extensions from the current Env.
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

// compose rebuilds what the host reads from the blocks.
func (a *Assembly) compose() {
	// Plugin hooks run after nib's own gate.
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
			// set indexes the child's sets, which omit the machinery.
			on = append(on, childExtension{spec: spec, prompt: ext.Prompt, set: len(sets) - 1})
			sets = append(sets, ext.Toolset)
			prompt = append(prompt, ext.Prompt)
			rows = append(rows, describe(ext.Toolset, "extension:"+spec.Name)...)
		}
	}
	// Server tools' read-only hints set whether approve mode asks.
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

	// Subagent sets omit the run machinery and delegation tools.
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
	// Skill directives run as bash calls through the hooks.
	a.Toolset.Tools = toolshell.Bind(a.Toolset.Tools, a.Toolset.Hooks)
	a.SystemPrompt = joinParts(prompt)
	a.Plugins = slices.Concat(rows, a.plugins.manifest(), a.agentRows, contextfile.Plugins(a.Root, a.files),
		skill.Plugins(a.skills), mcp.Plugins(a.servers, a.session), a2a.Plugins(a.remote))
}

// builtinOnly refuses a command that is not built in.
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

// toolNotes returns the tools' guidance prompt section, or "".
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

// describe returns manifest rows for set's tools and commands.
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

// Extensions lists registered extensions and whether each is on.
func (a *Assembly) Extensions() []ExtensionState {
	specs := a.registry.Specs()
	states := make([]ExtensionState, 0, len(specs))
	for _, spec := range specs {
		_, on := a.running[spec.Name]
		states = append(states, ExtensionState{Name: spec.Name, Description: spec.Description, On: on})
	}
	return states
}

// ProjectRoot returns dir's nearest ancestor holding a .git entry.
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

// warnRefused records the servers that will not start.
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

// Agent returns the session's agent on provider.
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
	// The goroutine ends when the agent closes the subscription.
	observe := a.presence.Follow()
	go func() {
		for ev := range sub.Events() {
			observe(ev)
		}
	}()
	a.presence.Start()
	return agent, nil
}

// SetProvider switches the model for the session's agent.
func (a *Assembly) SetProvider(provider llm.Provider) { a.meter.Set(provider) }

// Usage returns the tokens the session has used.
func (a *Assembly) Usage() budget.Session { return a.meter.Usage() }

// SetAsker sets who answers the MCP servers' questions.
func (a *Assembly) SetAsker(ask elicit.Asker) {
	a.ask = watchForms(ask, a.presence)
	a.session.SetAsker(a.ask)
}

// WatchServers sets onChange for MCP tool or prompt changes.
func (a *Assembly) WatchServers(onChange func()) {
	a.onChange = onChange
	a.session.Watch(onChange)
}

// Refresh rebuilds Toolset, SystemPrompt and Plugins from the blocks.
func (a *Assembly) Refresh() { a.compose() }

// StartSession runs the SessionStart hooks; source says why.
func (a *Assembly) StartSession(ctx context.Context, source string) {
	if text := a.Hooks.SessionStart(ctx, source); text != a.started {
		a.started = text
		a.compose()
	}
}

// EndSession runs the SessionEnd hooks; reason says why.
func (a *Assembly) EndSession(ctx context.Context, reason string) {
	a.presence.Close()
	a.Hooks.SessionEnd(ctx, reason)
}

// Close releases every block. A second call does nothing.
func (a *Assembly) Close() error {
	// Reporters are released first, before the hooks close.
	a.presence.Close()
	a.Hooks.Close()
	errs := []error{closeExtensions(slices.Collect(maps.Values(a.running)))}
	clear(a.running)
	errs = append(errs, a.session.Close())
	a.session = nil
	errs = append(errs, a.remote.Close())
	return errors.Join(errs...)
}
