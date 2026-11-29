package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/kit/acp"
	"github.com/latebit-io/nib/kit/hookspec"
	"github.com/latebit-io/nib/kit/mcp"
	"github.com/latebit-io/nib/kit/memory"
	"github.com/latebit-io/nib/kit/memory/demarkus"
	"github.com/latebit-io/nib/kit/nib"
	"github.com/latebit-io/nib/kit/permission"
)

// acpUsage lists what `nib acp` takes.
const acpUsage = `usage: nib acp [--approve] [--with names] [--without names] [--debug]
       nib acp login <profile>
  Speaks the Agent Client Protocol on stdin and stdout, for an editor to
  host nib. The editor names the project of each session. "login" is the
  sign-in an editor runs in a terminal; it is nib login.`

// acpModes are the permission modes, as the editor offers them. The
// first is the one a session starts in unless --approve is given.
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

// runACP is `nib acp`: nib hosted by an editor, one session for each
// the editor opens.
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
	// The protocol owns stdout: anything else printed there would break
	// it, so the rest of the program prints to stderr from here on.
	out := os.Stdout
	os.Stdout = os.Stderr

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cwd, err := resolveRoot("")
	if err != nil {
		return setupErr("resolve root: %v", err)
	}
	mem := &stores{dial: openMemory}
	return acp.Serve(ctx, os.Stdin, out, acp.Config{
		Info:        acp.Implementation{Name: brand.Name, Version: binaryVersion()},
		AuthMethods: signInMethods(nib.SignIns(cwd)),
		Open: func(ctx context.Context, req acp.OpenRequest) (*acp.Session, error) {
			return openACP(ctx, req, chosen, mem)
		},
	})
}

// stores shares each project's memory store among its sessions: a
// project's store has one host at a time, so a second open would fail.
type stores struct {
	// dial opens a project's store and returns how to close it.
	dial func(ctx context.Context, root string) (memory.Store, func() error, error)
	mu   sync.Mutex
	open []*sharedStore
}

// openMemory is [stores.dial] on the project's demarkus store.
func openMemory(ctx context.Context, root string) (memory.Store, func() error, error) {
	mem, err := demarkus.Open(ctx, root)
	if err != nil {
		return nil, nil, err
	}
	return mem.Store, mem.Close, nil
}

// sharedStore is one project's store and how many sessions hold it.
type sharedStore struct {
	dir   os.FileInfo // the project, however a session spells its path
	store memory.Store
	close func() error
	refs  int
}

// acquire returns root's store, opening it for the first session.
// release gives it back; the last one closes it.
func (s *stores) acquire(ctx context.Context, root string) (store memory.Store, release func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// By the directory itself: a link and its target are one project.
	// Resolved once, so the store opened is the one matched.
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, nil, fmt.Errorf("memory: %w", err)
	}
	dir, err := os.Stat(root)
	if err != nil {
		return nil, nil, fmt.Errorf("memory: %w", err)
	}
	var shared *sharedStore
	if i := slices.IndexFunc(s.open, func(o *sharedStore) bool { return os.SameFile(o.dir, dir) }); i >= 0 {
		shared = s.open[i]
	} else {
		store, closeStore, err := s.dial(ctx, root)
		if err != nil {
			return nil, nil, fmt.Errorf("memory: %w", err)
		}
		shared = &sharedStore{dir: dir, store: store, close: closeStore}
		s.open = append(s.open, shared)
	}
	shared.refs++
	return shared.store, sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if shared.refs--; shared.refs > 0 {
			return
		}
		s.open = slices.DeleteFunc(s.open, func(o *sharedStore) bool { return o == shared })
		if err := shared.close(); err != nil {
			slog.Warn("memory close", "err", err)
		}
	}), nil
}

// signInMethods offers each sign-in profile as a terminal method: the
// editor runs `nib acp login <profile>` and takes its exit code.
func signInMethods(profiles []string) []acp.AuthMethod {
	methods := make([]acp.AuthMethod, 0, len(profiles))
	for _, p := range profiles {
		methods = append(methods, acp.AuthMethod{
			ID: "login-" + p, Name: "Sign in to " + p, Type: acp.AuthTerminal, Args: []string{"login", p},
			Description: "Opens the provider's sign-in and keeps it for later sessions.",
		})
	}
	return methods
}

// editorServers turns the MCP servers an editor passes into the
// person's own. One nib cannot reach is named in skipped.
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

// openACP opens one session for the editor in the project it names.
// Missing credentials are the one failure the editor can help with.
func openACP(ctx context.Context, req acp.OpenRequest, chosen choices, mem *stores) (*acp.Session, error) {
	root := req.Dir
	resolved, provider, err := newProvider(root)
	if errors.Is(err, errNoCredentials) {
		return nil, fmt.Errorf("%w: %w", acp.ErrAuthRequired, err)
	}
	if err != nil {
		return nil, err
	}
	store, release, err := mem.acquire(ctx, root)
	if err != nil {
		return nil, err
	}
	var skipped []error
	chosen.session = newSessionID(time.Now(), "acp")
	chosen.editor = req.Client.Files()
	chosen.servers, skipped = editorServers(req.Servers)
	s, err := newSession(ctx, root, buildSystemPrompt(chosen.session), store, resolved, provider, chosen)
	if err != nil {
		release()
		return nil, err
	}
	return hostSession(req.Client, s, chosen.approve, skipped, func() {
		recordSession(store, chosen.session, "(editor session)", statusSuccess)
		release()
	})
}

// hostSession puts s behind an ACP session for the editor: its
// questions, modes, commands and notes go there. closed is called once
// the session has ended and its blocks are released.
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
	// Only where a plugin listens: each costs work at every prompt or answer.
	if hooks := s.assembly.Hooks; hooks.Has(hookspec.UserPromptSubmit) {
		opts.OnPrompt = hooks.Prompt
	}
	if hooks := s.assembly.Hooks; hooks.Has(hookspec.Stop) {
		opts.OnStop = hooks.Stop
	}
	front, err := acp.NewSession(opts)
	if err == nil {
		gate.SetAsker(front.Ask)
		// Through the session, which applies it with OnMode: one order
		// for the editor's switch and /approve.
		s.setMode = func(m permission.Mode) { front.SetMode(modeID(m)) }
		err = s.attach(front, acp.Commands(front), approve)
	}
	if err != nil {
		opts.OnClose()
		return nil, err
	}
	return front, nil
}
