package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/kit/acp"
	"github.com/latebit-io/nib/kit/mcp"
	"github.com/latebit-io/nib/kit/nib"
	"github.com/latebit-io/nib/kit/permission"
)

// acpUsage lists what `nib acp` takes.
const acpUsage = `usage: nib acp [--approve] [--with names] [--without names] [--debug]
       nib acp login <profile>
  Speaks the Agent Client Protocol on stdin and stdout, for an editor to
  host nib. The editor names the project of each session. "login" is the
  sign-in an editor runs in a terminal; it is nib login.`

// acpModes lists the editor's permission modes, default first.
var acpModes = []struct {
	acp.Mode
	mode permission.Mode
}{
	{acp.Mode{ID: "autonomous", Name: "Autonomous", Description: "Acts without asking. The shell still refuses risky commands."}, permission.Autonomous},
	{acp.Mode{ID: "approve", Name: "Approve", Description: "Asks before each call that may change something."}, permission.Approve},
}

// modeID names a permission mode as the editor knows it.
func modeID(m permission.Mode) string {
	for _, known := range acpModes {
		if known.mode == m {
			return known.ID
		}
	}
	return acpModes[0].ID
}

// runACP is `nib acp`: nib hosted by an editor.
func runACP(args []string) error {
	if len(args) > 0 && args[0] == "login" {
		return runLogin(args[1:])
	}
	var c config
	flags := flag.NewFlagSet("acp", flag.ContinueOnError)
	flags.BoolVar(&c.approve, "approve", false, "Start each session in approve mode")
	flags.StringVar(&c.with, "with", "", "Extensions to switch on, comma-separated")
	flags.StringVar(&c.without, "without", "", "Extensions to switch off, comma-separated")
	flags.BoolVar(&c.debug, "debug", false, debugUsage)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, acpUsage); flags.PrintDefaults() }
	if err := flags.Parse(args); err != nil {
		return setupErr("%v", err)
	}
	if flags.NArg() > 0 {
		return setupErr("%s", acpUsage)
	}
	setupLogging(c.debug)
	chosen, err := c.choices()
	if err != nil {
		return setupErr("%v", err)
	}
	// The protocol owns stdout; other output goes to stderr.
	out := os.Stdout
	os.Stdout = os.Stderr

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	cwd, err := resolveRoot("")
	if err != nil {
		return setupErr("resolve root: %v", err)
	}
	ensureMemory(ctx)
	return acp.Serve(ctx, os.Stdin, out, acp.Config{
		Info:        acp.Implementation{Name: brand.Name, Version: binaryVersion()},
		AuthMethods: signInMethods(nib.SignIns(cwd)),
		Open: func(ctx context.Context, req acp.OpenRequest) (*acp.Session, error) {
			return openACP(ctx, req, chosen)
		},
	})
}

// signInMethods offers each sign-in profile as a terminal method.
func signInMethods(profiles []string) []acp.AuthMethod {
	methods := make([]acp.AuthMethod, 0, len(profiles))
	for _, p := range profiles {
		// A profile under a reserved name takes no sign-in.
		if reserved(p) {
			continue
		}
		methods = append(methods, acp.AuthMethod{
			ID: "login-" + p, Name: "Sign in to " + p, Type: acp.AuthTerminal, Args: []string{"login", p},
			Description: "Opens the provider's sign-in and keeps it for later sessions.",
		})
	}
	return methods
}

// editorServers converts editor MCP servers; skipped names unsupported ones.
func editorServers(servers []acp.MCPServer) (out []mcp.Server, skipped []error) {
	pairs := func(list []acp.NameValue) map[string]string {
		if len(list) == 0 {
			return nil
		}
		m := make(map[string]string, len(list))
		for _, nv := range list {
			m[nv.Name] = nv.Value
		}
		return m
	}
	for _, s := range servers {
		server := mcp.Server{Name: s.Name, Origin: mcp.OriginUser, Source: "the editor"}
		switch {
		case s.Command != "":
			server.Command, server.Args, server.Env = s.Command, s.Args, pairs(s.Env)
		case s.URL != "" && s.Type == "http":
			server.URL, server.Headers = s.URL, pairs(s.Headers)
		default:
			skipped = append(skipped, fmt.Errorf("MCP server %s from the editor: only programs and HTTP endpoints are supported", s.Name))
			continue
		}
		out = append(out, server)
	}
	return out, skipped
}

// openACP opens one editor session in the named project.
func openACP(ctx context.Context, req acp.OpenRequest, chosen choices) (*acp.Session, error) {
	root := req.Dir
	resolved, provider, err := newProvider(root)
	switch {
	// A sign-in the editor can run is asked for.
	case errors.Is(err, errNoCredentials) && req.SignIn && !named(resolved) && !misnamed(resolved):
		return nil, fmt.Errorf("%w: %w", acp.ErrAuthRequired, err)
	// The sign-in command names the project's folder.
	case errors.Is(err, errNoCredentials) && req.SignIn && resolved.OAuthProvider != "" && !misnamed(resolved):
		return nil, fmt.Errorf("%w: %w — run %s", acp.ErrAuthRequired, errNoCredentials, otherTerminal(root, resolved.Profile))
	case (errors.Is(err, errNoCredentials) || errors.Is(err, llmconfig.ErrUntrusted)) && resolved != nil:
		provider = signedOutBy(err)
	case err != nil:
		return nil, err
	}
	var skipped []error
	chosen.session = newSessionID(time.Now(), "acp")
	chosen.transcript = true
	chosen.editor = req.Client.Files()
	chosen.servers, skipped = editorServers(req.Servers)
	s, err := newSession(ctx, root, systemPrompt, resolved, provider, chosen)
	if err != nil {
		return nil, err
	}
	return hostSession(req.Client, s, chosen.approve, skipped, func() {})
}

// hostSession serves s over ACP and calls closed afterwards.
func hostSession(client *acp.Client, s *session, approve bool, notes []error, closed func()) (*acp.Session, error) {
	gate := s.assembly.Permission
	start := permission.Autonomous
	if approve {
		start = permission.Approve
	}
	var lines []string
	for _, w := range slices.Concat(s.assembly.Warnings, notes) {
		lines = append(lines, warningLine(w, s.root))
	}
	opts := acp.SessionOptions{
		Client: client, Agent: s.agent, SystemPrompt: s.assembly.SystemPrompt,
		Describe: acp.Tools(s.root),
		Notes:    strings.Join(lines, "\n"),
		Options:  []acp.Option{s.modelSetting()},
		OnOption: s.chooseSetting,
		Mode:     modeID(start),
		OnMode: func(id string) {
			for _, known := range acpModes {
				if known.ID == id {
					gate.SetMode(known.mode)
				}
			}
		},
		OnClose: func() {
			s.close("other")
			closed()
		},
	}
	for _, known := range acpModes {
		opts.Modes = append(opts.Modes, known.Mode)
	}
	// The hooks are bound even when no plugin listens.
	opts.OnPrompt, opts.OnStop = s.gate(s.assembly.Hooks.Prompt), s.assembly.Hooks.Stop
	front, err := acp.NewSession(opts)
	if err == nil {
		gate.SetAsker(front.Ask)
		// /approve switches the mode through the session's OnMode.
		s.setMode = func(m permission.Mode) { front.SetMode(modeID(m)) }
		s.onModel = func() { front.SetOptions([]acp.Option{s.modelSetting()}) }
		s.say = front.Display
		err = s.attach(front, acp.Commands(front), approve)
	}
	if err != nil {
		opts.OnClose()
		return nil, err
	}
	return front, nil
}
