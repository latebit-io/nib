package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/latebit-io/nib/ai/oauth"
	"github.com/latebit-io/nib/kit/mcp"
	"github.com/latebit-io/nib/kit/nib"
)

// mcpUsage is `nib mcp`'s help.
const mcpUsage = `usage: nib mcp list [--root <path>]            show the MCP servers nib starts here, and those it refuses
       nib mcp add [options] <name> <command-or-url> [-- <args>...]
                                               keep a server, as claude mcp add does
           --scope local|user|project          for this project (the default), for every project,
                                               or in the project's .mcp.json
           --transport stdio|http              taken from the target when left out
           --env KEY=value, --header "Name: value", --client-id <id>, --root <path>
       nib mcp remove [--scope <scope>] <name> take a server out of the list that has it
       nib mcp trust [--root <path>]           allow the MCP servers this project's .mcp.json names
       nib mcp login [--root <path>] <server>  sign in to an HTTP MCP server in the browser and keep the sign-in`

// runMCP is `nib mcp`: list, add and remove keep the server lists, trust
// approves the project's, login signs in to one HTTP server. None needs
// a model.
func runMCP(args []string) error {
	if len(args) == 0 {
		return setupErr("%s", mcpUsage)
	}
	verb := args[0]
	switch verb {
	case "add":
		return addMCP(args[1:])
	case "remove":
		return removeMCP(args[1:])
	}
	root, rest, err := parseRooted("mcp "+verb, mcpUsage, args[1:])
	if err != nil {
		return err
	}
	switch {
	case verb == "list" && len(rest) == 0:
		return listMCP(root)
	case verb == "trust" && len(rest) == 0:
		return trustMCP(root)
	case verb == "login" && len(rest) == 1:
		return mcpLogin(root, rest[0])
	}
	return setupErr("%s", mcpUsage)
}

// trustStore opens the store of approved project server lists.
func trustStore() (*mcp.TrustStore, error) {
	path, err := mcp.DefaultTrustPath()
	if err != nil {
		return nil, err
	}
	return mcp.OpenTrustStore(path), nil
}

// trustMCP records the project's .mcp.json as approved and prints the
// servers it allows, so the person sees what they agreed to.
func trustMCP(dir string) error {
	root := nib.ProjectRoot(dir)
	store, err := trustStore()
	if err != nil {
		return setupErr("%v", err)
	}
	cfg, err := store.Approve(root)
	if err != nil {
		return setupErr("%v", err)
	}
	fmt.Printf("Trusted %s in %s. A changed file must be trusted again.\n", mcp.ProjectConfigName, root)
	for _, s := range cfg.Servers {
		fmt.Printf("  %s: %s\n", s.Name, s.Target())
	}
	for _, r := range cfg.Refused {
		fmt.Printf("  %s: still refused: %v\n", r.Server.Name, r.Err)
	}
	return nil
}

// tokenStore opens the store of the person's sign-ins to HTTP servers.
func tokenStore() (*mcp.TokenStore, error) {
	path, err := mcp.DefaultTokenPath()
	if err != nil {
		return nil, err
	}
	return mcp.OpenTokenStore(path), nil
}

// mcpDiscovery is where a session's server definitions come from: the
// person's own lists and the project's file, which needs approval.
func mcpDiscovery(root string) mcp.DiscoverOptions {
	// Without the store, the project's servers stay refused: the safe side.
	trust, err := trustStore()
	if err != nil {
		warn("MCP trust store", err)
	}
	user, err := mcp.ParseSpec(os.Getenv(envMCP), envMCP)
	if err != nil {
		warn("MCP servers", err)
	}
	file, err := mcp.DefaultUserConfigPath()
	if err != nil {
		warn("your MCP servers", err)
	}
	return mcp.DiscoverOptions{ProjectDir: nib.ProjectRoot(root), User: user, UserFile: file, Trust: trust}
}

// allServers is mcpDiscovery with the trusted plugins' servers, which a
// session adds itself: what `nib mcp list` and `login` must know of too.
func allServers(root string) mcp.DiscoverOptions {
	discovery := mcpDiscovery(root)
	store, err := pluginStore()
	if err != nil {
		warn("plugin store", err)
		return discovery
	}
	discovery.Plugins = nib.PluginServers(store)
	return discovery
}

// mcpLogin signs the person in to the named HTTP server through the
// browser and keeps the sign-in, which later sessions use and refresh.
func mcpLogin(root, name string) error {
	cfg, err := mcp.Discover(allServers(root))
	if err != nil {
		warn("MCP config", err)
	}
	i := slices.IndexFunc(cfg.Servers, func(s mcp.Server) bool { return s.Name == name })
	if i < 0 {
		if j := slices.IndexFunc(cfg.Refused, func(r mcp.Refusal) bool { return r.Server.Name == name }); j >= 0 {
			return setupErr("MCP server %s is not started: %v", name, cfg.Refused[j].Err)
		}
		return setupErr("no MCP server is named %s", name)
	}
	store, err := tokenStore()
	if err != nil {
		return setupErr("%v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err = mcp.Login(ctx, cfg.Servers[i], store, mcp.LoginOptions{
		Open:   oauth.OpenBrowser,
		Notify: func(msg string) { fmt.Fprintln(os.Stderr, msg) },
	})
	switch {
	case errors.Is(err, mcp.ErrNoLoginNeeded):
		fmt.Printf("%s did not ask for a sign-in; nothing to keep.\n", name)
		return nil
	case err != nil:
		return setupErr("sign-in to %s: %v", name, err)
	}
	fmt.Printf("Signed in to %s. Sessions use this sign-in and refresh it.\n", name)
	return nil
}

// listMCP prints the servers a session here would start and the ones it
// would refuse, each with the list it is kept in. It starts none.
func listMCP(root string) error {
	cfg, err := mcp.Discover(allServers(root))
	if err != nil {
		warn("MCP config", err)
	}
	if len(cfg.Servers)+len(cfg.Refused) == 0 {
		fmt.Println("No MCP servers. Keep one with: nib mcp add <name> <command-or-url>")
		return nil
	}
	kept := func(s mcp.Server) string {
		if s.Origin == mcp.OriginPlugin {
			return "plugin"
		}
		return cmp.Or(string(s.Scope), s.Source)
	}
	for _, s := range cfg.Servers {
		fmt.Printf("%s: %s (%s)\n", s.Name, s.Target(), kept(s))
	}
	for _, r := range cfg.Refused {
		hint := ""
		if errors.Is(r.Err, mcp.ErrUntrusted) {
			hint = "; allow them with: " + trustCommand(root)
		}
		fmt.Printf("%s: %s (%s) refused: %v%s\n", r.Server.Name, r.Server.Target(), kept(r.Server), r.Err, hint)
	}
	return nil
}

// mcpOptions are the options of `nib mcp add` and `nib mcp remove`.
type mcpOptions struct {
	root, scope, transport, clientID string
	env, headers                     []string
}

// trustCommand is the command that allows the project's servers at root.
func trustCommand(root string) string {
	return strings.TrimSpace("nib mcp trust " + rootArg(root))
}

// parseMCP reads a command line as Claude Code's mcp commands take it: an
// option may follow the name, and all after -- belongs to the server.
func parseMCP(verb string, args []string) (opts mcpOptions, rest []string, err error) {
	var own []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, own = args[:i], args[i+1:]
	}
	flags := flag.NewFlagSet("mcp "+verb, flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, mcpUsage) }
	debugLog := flags.Bool("debug", false, debugUsage)
	flags.StringVar(&opts.root, "root", "", "")
	flags.StringVar(&opts.clientID, "client-id", "", "")
	add := func(to *[]string) func(string) error {
		return func(v string) error { *to = append(*to, v); return nil }
	}
	for _, name := range []string{"s", "scope"} {
		flags.StringVar(&opts.scope, name, "", "")
	}
	for _, name := range []string{"t", "transport"} {
		flags.StringVar(&opts.transport, name, "", "")
	}
	for _, name := range []string{"e", "env"} {
		flags.Func(name, "", add(&opts.env))
	}
	for _, name := range []string{"H", "header"} {
		flags.Func(name, "", add(&opts.headers))
	}
	// The flag package stops at a name: it is run again on what follows.
	for len(args) > 0 {
		if err := flags.Parse(args); err != nil {
			return opts, nil, setupErr("%v", err)
		}
		if flags.NArg() == 0 {
			break
		}
		rest, args = append(rest, flags.Arg(0)), flags.Args()[1:]
	}
	setupLogging(*debugLog)
	return opts, append(rest, own...), nil
}

// lists opens the server lists for the project of root ("" is the
// working directory).
func (o mcpOptions) lists() (mcp.Lists, error) {
	root, err := resolveRoot(o.root)
	if err != nil {
		return mcp.Lists{}, setupErr("resolve root: %v", err)
	}
	file, err := mcp.DefaultUserConfigPath()
	if err != nil {
		return mcp.Lists{}, setupErr("%v", err)
	}
	return mcp.Lists{UserFile: file, ProjectDir: nib.ProjectRoot(root)}, nil
}

// pairs splits each of items at sep into a name and a value, which is
// kept as it was given: a space in it may be meant.
func pairs(items []string, sep, what string) (map[string]string, error) {
	if len(items) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for _, item := range items {
		name, value, ok := strings.Cut(item, sep)
		if name = strings.TrimSpace(name); !ok || name == "" {
			return nil, setupErr("%s %q: want %s", what, item, "name"+sep+"value")
		}
		out[name] = value
	}
	return out, nil
}

// addMCP is `nib mcp add`: it keeps a server in one of the lists.
func addMCP(args []string) error {
	opts, rest, err := parseMCP("add", args)
	if err != nil {
		return err
	}
	if len(rest) < 2 {
		return setupErr("%s", mcpUsage)
	}
	server, err := mcp.NewServer(rest[0], opts.transport, rest[1], rest[2:])
	if err != nil {
		return setupErr("%v", err)
	}
	server.ClientID = opts.clientID
	if server.Env, err = pairs(opts.env, "=", "--env"); err != nil {
		return err
	}
	if server.Headers, err = pairs(opts.headers, ":", "--header"); err != nil {
		return err
	}
	// A header is written "Name: value": the space after the colon is not part of it.
	for name, value := range server.Headers {
		server.Headers[name] = strings.TrimSpace(value)
	}
	lists, err := opts.lists()
	if err != nil {
		return err
	}
	scope := mcp.Scope(cmp.Or(opts.scope, string(mcp.ScopeLocal)))
	path, err := lists.Add(scope, server)
	if err != nil {
		return setupErr("%v", err)
	}
	fmt.Printf("Added %s (%s) to the %s list in %s. It starts with the next session.\n", server.Name, server.Target(), scope, path)
	if scope == mcp.ScopeProject {
		fmt.Println("The project's list changed; allow it with: " + trustCommand(lists.ProjectDir))
	}
	return nil
}

// removeMCP is `nib mcp remove`: it takes a server out of its list.
func removeMCP(args []string) error {
	opts, rest, err := parseMCP("remove", args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return setupErr("%s", mcpUsage)
	}
	lists, err := opts.lists()
	if err != nil {
		return err
	}
	scope, err := lists.Remove(mcp.Scope(opts.scope), rest[0])
	if err != nil {
		return setupErr("%v", err)
	}
	fmt.Printf("Removed %s from the %s list.\n", rest[0], scope)
	if scope == mcp.ScopeProject {
		fmt.Println("The project's list changed; allow it with: " + trustCommand(lists.ProjectDir))
	}
	return nil
}
