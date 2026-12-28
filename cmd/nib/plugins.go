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

// choices holds a session's settings from configuration and flags.
type choices struct {
	switches extension.Switches
	approve  bool
	limits   nib.Limits
	session  string // the session's id, for hooks
	// transcript keeps a log of tool calls for hooks.
	transcript bool
	// providerFor builds a subagent's model on the profile in use.
	providerFor func(model, effort string) (llm.Provider, error)
	// editor and servers come from the session's hosting editor.
	editor  editor.Files
	servers []mcp.Server
}

// providerFor builds one cached provider per model and effort.
func providerFor(current func() *llmconfig.Resolved) func(model, effort string) (llm.Provider, error) {
	var mu sync.Mutex
	var from *llmconfig.Resolved
	built := map[string]llm.Provider{}
	return func(model, effort string) (llm.Provider, error) {
		now := current()
		next := *now
		next.Model = cmp.Or(model, next.Model)
		next.Effort = cmp.Or(effort, next.Effort)
		key := next.Profile + "\x00" + next.Model + "\x00" + next.Effort
		mu.Lock()
		defer mu.Unlock()
		// A switch or new sign-in empties the cache.
		if now != from {
			from, built = now, map[string]llm.Provider{}
		}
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

// extensions is the registry of the extensions nib ships.
func extensions() (*extension.Registry, error) {
	return extension.NewRegistry(workspace.Spec(), code.Spec(), patch.Spec(), todo.Spec(), herdr.Spec())
}

// assemble builds root's session blocks; the caller closes them.
func assemble(ctx context.Context, root, prompt string, chosen choices) (*nib.Assembly, error) {
	registry, err := extensions()
	if err != nil {
		return nil, err
	}
	// Without the store, servers needing a sign-in fail.
	tokens, err := tokenStore()
	if err != nil {
		warn("MCP sign-in store", err)
	}
	// Without the store, no plugin loads.
	plugins, err := pluginStore()
	if err != nil {
		warn("plugin store", err)
	}
	discovery := mcpDiscovery(root)
	// The editor's servers go after the person's own list.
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
	// A hook's note for the person goes to stderr.
	a.Hooks.SetMessenger(func(plugin, text string) { fmt.Fprintln(os.Stderr, printable(plugin+": "+text)) })
	printWarnings(a.Warnings, root)
	return a, nil
}

// printWarnings prints the warnings an assembly survived.
func printWarnings(warnings []error, root string) {
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, printable(warningLine(w, root)))
	}
}

// warningLine formats one warning and any command settling it.
func warningLine(w error, root string) string {
	if errors.Is(w, mcp.ErrUntrusted) {
		return fmt.Sprintf("note: %v; run %s to allow them", w, trustCommand(root))
	}
	if errors.Is(w, llmconfig.ErrUntrusted) {
		return fmt.Sprintf("note: %v", trustHint(root, w))
	}
	if login, ok := errors.AsType[*mcp.LoginRequiredError](w); ok {
		return fmt.Sprintf("note: %v; run nib mcp login %s%s", w, rootArg(root), shellQuote(login.Server))
	}
	slog.Warn("assemble", "err", w)
	return fmt.Sprintf("warning: %v", w)
}

// configuredSwitches reads the person's extension choices; unusable files warn.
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

// printPlugins prints the manifest: the provider and every block.
func printPlugins(ctx context.Context, root string, chosen choices) error {
	resolved, err := nib.ResolveProvider(root)
	if err != nil {
		slog.Debug("plugins: oauth store unavailable", "err", err)
	}
	provider := kit.Plugin{Kind: kit.KindProvider, Name: "(none)", Description: "no LLM credentials — " + credentialHint(resolved, root)}
	if held := heldStart(root, resolved.Profile); held != nil {
		provider.Description = held.Error()
	}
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
