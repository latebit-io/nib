package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/cmd/nib/internal/herdr"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/editor"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/extension/code"
	"github.com/latebit-io/nib/kit/extension/patch"
	"github.com/latebit-io/nib/kit/extension/todo"
	"github.com/latebit-io/nib/kit/extension/workspace"
	"github.com/latebit-io/nib/kit/mcp"
	"github.com/latebit-io/nib/kit/nib"
)

// choices is what the person chose for a session, from configuration
// and flags.
type choices struct {
	switches extension.Switches
	approve  bool
	limits   nib.Limits
	session  string // the session's id, for hooks
	// transcript keeps the hooks a log of the session's tool calls.
	transcript bool
	// providerFor builds a subagent's model on the profile in use.
	providerFor func(model, effort string) (llm.Provider, error)
	// editor and servers come from an editor hosting the session: its
	// open files, and the MCP servers it asks the session to use.
	editor  editor.Files
	servers []mcp.Server
}

// providerFor builds providers on the profile current returns, with a
// subagent's model and effort in place of the session's. Each is built
// once and kept: a provider holds its connections and its output limit.
func providerFor(current func() *llmconfig.Resolved) func(model, effort string) (llm.Provider, error) {
	var mu sync.Mutex
	built := map[string]llm.Provider{}
	return func(model, effort string) (llm.Provider, error) {
		next := *current()
		next.Model = cmp.Or(model, next.Model)
		next.Effort = cmp.Or(effort, next.Effort)
		key := next.Profile + "\x00" + next.Model + "\x00" + next.Effort
		mu.Lock()
		defer mu.Unlock()
		if p, ok := built[key]; ok {
			return p, nil
		}
		p := next.NewProvider()
		if p == nil {
			return nil, fmt.Errorf("no provider for model %q on profile %s", next.Model, next.Profile)
		}
		built[key] = p
		return p, nil
	}
}

// assemble builds the session's blocks for root: the one assembly a
// run, a session and `--plugins` all use, so the manifest cannot drift
// from the run. Warnings go to stderr. The caller closes the result.
func assemble(ctx context.Context, root, prompt string, chosen choices) (*nib.Assembly, error) {
	registry, err := extension.NewRegistry(workspace.Spec(), code.Spec(), patch.Spec(), todo.Spec(), herdr.Spec())
	if err != nil {
		return nil, err
	}
	// Without the store, servers that need a sign-in fail with a reason.
	tokens, err := tokenStore()
	if err != nil {
		warn("MCP sign-in store", err)
	}
	// Without the store, no plugin loads: the session still works.
	plugins, err := pluginStore()
	if err != nil {
		warn("plugin store", err)
	}
	discovery := mcpDiscovery(root)
	// After the person's own list: a name of theirs is not taken over.
	discovery.User = append(discovery.User, chosen.servers...)
	a, err := nib.Assemble(ctx, nib.Options{
		Dir:          root,
		SystemPrompt: prompt,
		Editor:       chosen.editor,
		MCP:          discovery,
		MCPTokens:    tokens,
		A2A:          a2aAgents(),
		Extensions:   registry,
		Switches:     chosen.switches,
		Limits:       chosen.limits,
		Plugins:      plugins,
		SessionID:    chosen.session,
		Transcript:   chosen.transcript,
		ProviderFor:  chosen.providerFor,
	})
	if err != nil {
		return nil, err
	}
	// A hook's note for the person: on stderr, where the warnings go.
	a.Hooks.SetMessenger(func(plugin, text string) { fmt.Fprintf(os.Stderr, "%s: %s\n", plugin, text) })
	printWarnings(a.Warnings, root)
	return a, nil
}

// printWarnings reports what an assembly survived. Servers waiting
// for approval get the command that gives it.
func printWarnings(warnings []error, root string) {
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, warningLine(w, root))
	}
}

// warningLine is one warning as the person reads it, with the command
// that settles it when there is one.
func warningLine(w error, root string) string {
	if errors.Is(w, mcp.ErrUntrusted) {
		return fmt.Sprintf("note: %v; run %s to allow them", w, trustCommand(root))
	}
	if login, ok := errors.AsType[*mcp.LoginRequiredError](w); ok {
		return fmt.Sprintf("note: %v; run nib mcp login %s%s", w, rootArg(root), shellQuote(login.Server))
	}
	slog.Warn("assemble", "err", w)
	return fmt.Sprintf("warning: %v", w)
}

// configuredSwitches reads the person's extension choices. A file that
// cannot be used is reported and ignored: the defaults still give a
// working session.
func configuredSwitches() extension.Switches {
	path, err := extension.DefaultSwitchesPath()
	if err != nil {
		warn("extension config", err)
		return extension.Switches{}
	}
	switches, err := extension.LoadSwitches(path)
	if err != nil {
		warn("extension config", err)
	}
	return switches
}

// closeAssembly stops what the assembly started (MCP servers).
func closeAssembly(a *nib.Assembly) {
	if err := a.Close(); err != nil {
		slog.Warn("assembly close", "err", err)
	}
}

// printPlugins prints the manifest: the provider and every
// block the session would run with. A broken sign-in store degrades to
// "(none)": the manifest is a diagnostic and must still print.
func printPlugins(ctx context.Context, root string, chosen choices) error {
	resolved, err := nib.ResolveProvider(root)
	if err != nil {
		slog.Debug("plugins: oauth store unavailable", "err", err)
	}
	provider := kit.Plugin{Kind: kit.KindProvider, Name: "(none)", Description: "no LLM credentials — " + credentialHint(resolved, root)}
	if resolved.HasProvider() {
		provider = kit.Plugin{Kind: kit.KindProvider, Name: resolved.Profile, Description: resolved.DisplayModel()}
	}
	a, err := assemble(ctx, root, "", chosen)
	if err != nil {
		return setupErr("%v", err)
	}
	defer closeAssembly(a)

	plugins := append([]kit.Plugin{provider}, a.Plugins...)
	fmt.Print(kit.RenderPlugins(plugins))
	return nil
}
