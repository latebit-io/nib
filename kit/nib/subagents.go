package nib

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/agentdef"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/internal/worktree"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/skill"
	"github.com/latebit-io/nib/kit/subagent"
	"github.com/latebit-io/nib/kit/tools/files"
)

// child is what a subagent is built from, as compose last left it: the
// session's toolsets (without the run machinery and the delegation
// tools), merged, and its project text.
type child struct {
	sets   []kit.Toolset
	merged kit.Toolset
	// extensions are the ones that are on: sets[e.set] is each one's, and
	// its prompt comes before rest, the project text after them.
	extensions []childExtension
	rest       []string
}

// childExtension is an extension that is on, as a child would rebuild it.
type childExtension struct {
	spec   extension.Spec
	prompt string
	set    int
}

// newChild merges sets into what a child gets.
func newChild(sets []kit.Toolset, extensions []childExtension, rest []string) *child {
	return &child{sets: sets, merged: kit.Merge(sets...), extensions: extensions, rest: rest}
}

// prompt is the child's project text, with the extensions' prompts first.
func (c *child) prompt() string {
	parts := make([]string, 0, len(c.extensions)+len(c.rest))
	for _, e := range c.extensions {
		parts = append(parts, e.prompt)
	}
	return joinParts(append(parts, c.rest...))
}

// childHooks returns a child's hooks, built fresh for its provider: the
// run machinery over gate, then hooks.
func (a *Assembly) childHooks(gate *permission.Gate, hooks func() kit.Hooks) func(llm.Provider) kit.Hooks {
	return func(p llm.Provider) kit.Hooks {
		limit, _ := p.(llm.OutputCapEscalator) // nil: truncation retries without raising a limit
		return kit.Merge(machinery(limit, gate, a.newTrimmer()), kit.Toolset{Hooks: hooks()}).Hooks
	}
}

// withPersona returns a child's system prompt: its persona, then text.
func withPersona(text func() string) func(string) string {
	return func(persona string) string { return strings.TrimSpace(strings.TrimSpace(persona) + "\n\n" + text()) }
}

// worktreeNote opens the prompt of a child in a worktree: %s is the
// worktree's directory, then its branch.
const worktreeNote = `## Worktree

You work in a git worktree of the project at %s, on branch %s: the project as of its last commit, without uncommitted changes. What you change stays there for the person to review. Say in your answer what you changed and whether you committed it.`

// worktree is the host for a child in a git worktree of its own: base,
// with the extensions that are on built again there in place of the
// session's, their policies on an overlay of the session's gate.
func (a *Assembly) worktree(ctx context.Context, base subagent.Host, name string) (subagent.Host, func() string, error) {
	tree, err := worktree.Add(ctx, a.Root, name)
	if err != nil {
		return subagent.Host{}, nil, err
	}
	c := a.child.Load()
	env := a.env
	env.Root, env.Dir, env.Permission = tree.Dir, tree.Dir, a.Permission.Overlay()
	// The editor has the project open, not this copy of it.
	env.Editor = nil
	// The same directory inside the worktree, unless git does not track it.
	if rel, err := filepath.Rel(a.Root, a.env.Dir); err == nil {
		if info, err := os.Stat(filepath.Join(tree.Dir, rel)); err == nil && info.IsDir() {
			env.Dir = filepath.Join(tree.Dir, rel)
		}
	}
	var built []extension.Extension
	// Each extension's toolset, hooks included, takes its place: a host
	// tool of the same name stays first, as in the session.
	sets, extensions := slices.Clone(c.sets), slices.Clone(c.extensions)
	for i, e := range extensions {
		ext, err := e.spec.New(ctx, env)
		if err != nil {
			err = errors.Join(fmt.Errorf("extension %s: %w", e.spec.Name, err), closeExtensions(built))
			if note := tree.Finish(); note != "" {
				err = errors.Join(err, errors.New(note))
			}
			return subagent.Host{}, nil, err
		}
		built = append(built, ext)
		sets[e.set], extensions[i].prompt = ext.Toolset, ext.Prompt
	}
	here := newChild(sets, extensions, c.rest)
	prompt := fmt.Sprintf(worktreeNote, tree.Dir, tree.Branch) + "\n\n" + here.prompt()
	h := base
	h.Tools = func() []kit.Tool { return here.merged.Tools }
	h.Hooks = a.childHooks(env.Permission, func() kit.Hooks { return here.merged.Hooks })
	h.Prompt = withPersona(func() string { return prompt })
	h.Resolve = func(p string) (string, error) { return files.Resolve(env.Root, env.Dir, p) }
	h.Worktree = nil // a child has no delegation tools
	finish := func() string {
		if err := closeExtensions(built); err != nil {
			slog.Warn("nib: closing a worktree's extensions", "err", err)
		}
		return tree.Finish()
	}
	return h, finish, nil
}

// closeExtensions closes every extension that has a Close.
func closeExtensions(exts []extension.Extension) error {
	var errs []error
	for _, ext := range exts {
		if ext.Close != nil {
			errs = append(errs, ext.Close())
		}
	}
	return errors.Join(errs...)
}

// delegation builds the tools that hand a task to a subagent: one per
// agent definition and one per forked skill. They need no approval of
// their own: each call the child makes goes through the gate.
func (a *Assembly) delegation(defs []agentdef.Definition, providerFor func(model, effort string) (llm.Provider, error)) {
	host := subagent.Host{
		Provider: func(model, effort string) (llm.Provider, error) {
			if model == "" && effort == "" {
				return a.meter, nil
			}
			if providerFor == nil {
				return nil, errors.New("this session cannot choose another model")
			}
			p, err := providerFor(model, effort)
			if err != nil {
				return nil, err
			}
			// Counted in the session, budget included.
			return a.meter.Branch(p), nil
		},
		Tools:  func() []kit.Tool { return a.child.Load().merged.Tools },
		Hooks:  a.childHooks(a.Permission, func() kit.Hooks { return a.child.Load().merged.Hooks }),
		Prompt: withPersona(func() string { return a.child.Load().prompt() }),
		OnStop: a.Hooks.SubagentStop,
		Skills: a.skillText,
		Resolve: func(p string) (string, error) {
			return files.Resolve(a.Root, a.env.Dir, p)
		},
	}
	host.Worktree = func(ctx context.Context, name string) (subagent.Host, func() string, error) {
		return a.worktree(ctx, host, name)
	}
	agents, errs := subagent.AgentTools(defs, host)
	a.Warnings = append(a.Warnings, errs...)
	forks, errs := subagent.ForkTools(a.skills.Forking, host)
	a.Warnings = append(a.Warnings, errs...)
	a.delegates = append(agents, forks...)
	for _, t := range a.delegates {
		a.Permission.Register(t.Definition().Function.Name, permission.Unasked)
	}
	// The manifest lists the agents that start, with where each came from.
	for _, t := range agents {
		name := t.Definition().Function.Name
		i := slices.IndexFunc(defs, func(d agentdef.Definition) bool { return subagent.ToolNamePrefix+d.Name == name })
		source := string(defs[i].Source)
		if defs[i].PluginID != "" {
			source = "plugin:" + defs[i].PluginID
		}
		a.agentRows = append(a.agentRows, kit.Plugin{Kind: kit.KindAgent, Name: name, Description: defs[i].Description, Source: source})
	}
}

// skillText returns the instructions of the named skills, each under its
// name, and the names the session has no skill for.
func (a *Assembly) skillText(names []string) (text string, missing []string) {
	var parts []string
	for _, name := range names {
		i := slices.IndexFunc(a.skills.Loaded, func(s skill.Skill) bool { return s.Name == name })
		if i < 0 {
			missing = append(missing, name)
			continue
		}
		parts = append(parts, "### "+name+"\n\n"+strings.TrimSpace(a.skills.Loaded[i].Body))
	}
	return strings.Join(parts, "\n\n"), missing
}
