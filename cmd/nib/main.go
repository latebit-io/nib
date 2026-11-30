// Command nib is the base agent: the default assembly of kit blocks,
// built on kit/, ai/ and stdlib only. See README.md for usage.
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unicode"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/kit/budget"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/memory"
	"github.com/latebit-io/nib/kit/memory/demarkus"
	"github.com/latebit-io/nib/kit/nib"
)

//go:embed prompt.md
var systemPromptTemplate string

// debugLogName is the debug log's file name in the cache directory.
const debugLogName = brand.Name + "-debug.log"

// debugUsage is the --debug flag's help, for nib and nib serve alike.
const debugUsage = "Debug logging to <user-cache-dir>/" + brand.ConfigDirName + "/" + debugLogName

// setupError is a configuration or environment failure: main exits
// with code 2 for it (vs code 1 for agent runtime errors).
type setupError struct{ err error }

// Error implements error.
func (e setupError) Error() string { return e.err.Error() }

// Unwrap returns what the failure wraps, for code that asks which it is.
func (e setupError) Unwrap() error { return e.err }

// errNoCredentials is in the chain of the [setupError] for a model
// profile with no key or sign-in: an editor can offer the sign-in.
var errNoCredentials = errors.New("no LLM credentials")

// setupErr formats a [setupError], as [fmt.Errorf] does.
func setupErr(format string, args ...any) error {
	return setupError{fmt.Errorf(format, args...)}
}

func main() {
	err := run()
	if err == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	if _, ok := errors.AsType[setupError](err); ok {
		os.Exit(2)
	}
	os.Exit(1)
}

// What --output takes.
const (
	outputText = "text"
	outputJSON = "json"
)

// config holds parsed command-line arguments.
type config struct {
	message string
	output  string
	root    string
	list    bool
	show    string
	plugins bool
	with    string
	without string
	approve bool
	budget  int
	debug   bool
}

// interactive reports whether no flag asked for anything else: the
// default is a session in the terminal.
func (c config) interactive() bool {
	return c.message == "" && !c.reads() && !c.plugins
}

// reads reports whether the flags only print past sessions: no agent
// runs, so run settings cannot stop it.
func (c config) reads() bool { return c.list || c.show != "" }

// validate refuses flags that cannot go together, before anything
// starts.
func (c config) validate() error {
	switch c.output {
	case "":
	case outputText, outputJSON:
		if c.message == "" {
			return errors.New("--output needs -m: only a single run prints a result")
		}
	default:
		return fmt.Errorf("--output %q: want %s or %s", c.output, outputText, outputJSON)
	}
	if c.approve && !c.interactive() && !c.reads() {
		return errors.New("--approve needs a session: a single run has nobody to ask")
	}
	return nil
}

// choices merges configuration, environment and flags; the later one
// decides.
func (c config) choices() (choices, error) {
	chosen := choices{switches: configuredSwitches().Then(c.switches()), approve: c.approve}
	// The flag decides, so a bad environment value does not matter then.
	budgetCap := c.budget
	if budgetCap == 0 {
		var err error
		if budgetCap, err = budget.ParseEnvCap(os.Getenv(envTaskTokenBudget)); err != nil {
			return chosen, fmt.Errorf("%s: %w", envTaskTokenBudget, err)
		}
	}
	chosen.limits = nib.Limits{
		TokenBudget: budgetCap,
		NoTrimming:  os.Getenv(envToolOutputCapDisabled) != "",
	}
	return chosen, nil
}

// switches returns the extensions this run's flags switch on and off.
func (c config) switches() extension.Switches {
	list := func(s string) []string {
		var names []string
		for name := range strings.SplitSeq(s, ",") {
			if name = strings.TrimSpace(name); name != "" {
				names = append(names, name)
			}
		}
		return names
	}
	return extension.Switches{Enable: list(c.with), Disable: list(c.without)}
}

func parseArgs() config {
	var c config
	flag.StringVar(&c.message, "m", "", "Message: runs nib once with this prompt instead of starting a session; - reads it from stdin")
	flag.StringVar(&c.output, "output", "", "With -m, what the run prints: text (the answer, the default) or json (success, summary, errors)")
	flag.StringVar(&c.root, "root", "", "Working directory for bash and demarkus root (default: cwd)")
	flag.BoolVar(&c.list, "list", false, "Print the session index and exit")
	flag.StringVar(&c.show, "show", "", "Print a specific session's memory page and exit")
	flag.BoolVar(&c.plugins, "plugins", false, "Print the wired plug-in manifest (provider, store, tools, commands) and exit")
	flag.StringVar(&c.with, "with", "", "Extensions to switch on for this run, comma-separated")
	flag.StringVar(&c.without, "without", "", "Extensions to switch off for this run, comma-separated")
	flag.BoolVar(&c.approve, "approve", false, "Start the session in approve mode: ask before each command and file change")
	flag.IntVar(&c.budget, "budget", 0, "End the session's runs once this many tokens are used (default: "+envTaskTokenBudget+", else none)")
	flag.BoolVar(&c.debug, "debug", false, debugUsage)
	flag.Parse()
	return c
}

func run() error {
	// Subcommands of their own, before the flags: nib plugin, serve, acp, login, mcp.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "plugin":
			return runPlugin(os.Args[2:])
		case "serve":
			return runServe(os.Args[2:])
		case "acp":
			return runACP(os.Args[2:])
		case "login":
			return runLogin(os.Args[2:])
		case "mcp":
			return runMCP(os.Args[2:])
		}
	}
	cfg := parseArgs()
	if err := cfg.validate(); err != nil {
		return setupErr("%v", err)
	}

	setupLogging(cfg.debug)

	root, err := resolveRoot(cfg.root)
	if err != nil {
		return setupErr("resolve root: %v", err)
	}
	// Settled before the memory server starts, cheapest first: a bad
	// setting or message then costs nothing.
	var chosen choices
	if !cfg.reads() {
		if chosen, err = cfg.choices(); err != nil {
			return setupErr("%v", err)
		}
		if !cfg.plugins {
			if cfg.message, err = messageFrom(cfg.message, os.Stdin); err != nil {
				return err
			}
		}
	}

	// An interactive session takes Ctrl-C itself: it stops a run
	// without ending the session.
	signals := []os.Signal{syscall.SIGTERM}
	var interrupt chan os.Signal
	if cfg.interactive() {
		interrupt = make(chan os.Signal, 1)
		signal.Notify(interrupt, os.Interrupt)
		defer signal.Stop(interrupt)
	} else {
		signals = append(signals, os.Interrupt)
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()
	// Nothing reads interrupt until the session runs, so until then
	// Ctrl-C cancels the startup instead.
	startCtx, started := cancelOn(ctx, interrupt)
	defer started()

	mem, err := demarkus.Open(startCtx, root)
	if err != nil {
		return setupErr("memory: %v", err)
	}
	defer func() {
		if cerr := mem.Close(); cerr != nil {
			slog.Warn("memory close", "err", cerr)
		}
	}()

	switch {
	case cfg.list:
		return listSessions(ctx, mem.Store)
	case cfg.show != "":
		return showSession(ctx, mem.Store, cfg.show)
	case cfg.plugins:
		return printPlugins(ctx, root, mem.Store, chosen)
	case cfg.interactive():
		return runInteractive(ctx, startCtx, started, root, mem.Store, chosen, interrupt)
	default:
		return runAgent(ctx, root, mem.Store, cfg.message, chosen, cfg.output == outputJSON)
	}
}

// cancelOn returns a context that the first value on interrupt
// cancels, until release is called. After that interrupt belongs to
// whoever reads it next, and the context lives as long as ctx.
func cancelOn(ctx context.Context, interrupt <-chan os.Signal) (startCtx context.Context, release func()) {
	startCtx, cancel := context.WithCancel(ctx)
	released, gone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(gone)
		select {
		case <-interrupt:
			cancel()
		case <-released:
		case <-ctx.Done():
		}
	}()
	// Waits for the goroutine: a signal sent after release returns must
	// find nobody else reading the channel.
	return startCtx, sync.OnceFunc(func() {
		close(released)
		<-gone
	})
}

// warn reports a problem the run survives. slog alone would hide it:
// without --debug it is discarded.
func warn(what string, err error) {
	fmt.Fprintf(os.Stderr, "warning: %s: %v\n", what, err)
	slog.Warn(what, "err", err)
}

// setupLogging configures slog. Debug mode writes to a per-user cache
// file (single-user trust boundary, safe against /tmp + O_TRUNC symlink
// clobber). Losing the debug log is not a reason to refuse to run: open
// failures warn and continue. The file handle is intentionally not
// closed: process lifetime is the only meaningful scope for a
// single-shot CLI.
func setupLogging(debug bool) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if !debug {
		return
	}
	f, err := openDebugLog(debugLogName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v — proceeding without debug log\n", err)
		return
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

// openDebugLog opens (truncating) name in nib's directory under the
// person's cache directory, which is theirs alone: a fixed name is safe
// to truncate. The caller owns the returned file.
func openDebugLog(name string) (*os.File, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return nil, fmt.Errorf("resolve user cache dir: %w", err)
	}
	logDir := filepath.Join(cacheDir, brand.ConfigDirName)
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, fmt.Errorf("create log dir %s: %w", logDir, err)
	}
	logPath := filepath.Join(logDir, name)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return nil, fmt.Errorf("open debug log %s: %w", logPath, err)
	}
	return f, nil
}

// resolveRoot returns the working directory for bash and demarkus. The
// override flag takes precedence when set; otherwise cwd.
func resolveRoot(override string) (string, error) {
	if override != "" {
		abs, err := filepath.Abs(override)
		if err != nil {
			return "", err
		}
		info, err := os.Stat(abs)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%s is not a directory", override)
		}
		return abs, nil
	}
	return os.Getwd()
}

// parseRooted parses a subcommand's --root and --debug, sets up the
// logging, and returns the root and the arguments after the flags.
func parseRooted(name, usage string, args []string) (root string, rest []string, err error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	rootFlag := flags.String("root", "", "Working directory whose project is read (default: cwd)")
	debugLog := flags.Bool("debug", false, debugUsage)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, usage); flags.PrintDefaults() }
	if err := flags.Parse(args); err != nil {
		return "", nil, setupErr("%v", err)
	}
	setupLogging(*debugLog)
	if root, err = resolveRoot(*rootFlag); err != nil {
		return "", nil, setupErr("resolve root: %v", err)
	}
	return root, flags.Args(), nil
}

// rootArg is the --root a printed command needs to read root's project
// files, or "" when root is the working directory.
func rootArg(root string) string {
	if wd, err := os.Getwd(); err == nil && wd == root {
		return ""
	}
	return "--root " + shellQuote(root) + " "
}

// shellQuote quotes s for a POSIX shell, unless it is plain already.
func shellQuote(s string) string {
	plain := s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_./:@+,=", r)
	})
	if plain {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// credentialHint produces a "set X or configure Y" message tailored to
// the resolved profile so users see the actual env var name when one is
// configured, not just the LLM_API_KEY default.
func credentialHint(r *llmconfig.Resolved, root string) string {
	if r != nil && r.OAuthProvider != "" {
		return "run nib login " + rootArg(root) + shellQuote(r.Profile)
	}
	cfgPath := llmconfig.GlobalConfigPath()
	if cfgPath == "" {
		cfgPath = "<user-config-dir>/" + brand.ConfigDirName + "/llm.json"
	}
	if r != nil && r.APIKeyEnv != "" {
		return fmt.Sprintf("set %s or configure %s", r.APIKeyEnv, cfgPath)
	}
	return fmt.Sprintf("set LLM_API_KEY or configure %s", cfgPath)
}

// buildSystemPrompt expands the embedded prompt template with the
// session ID, so the agent knows the exact path to write to.
func buildSystemPrompt(sessionID string) string {
	return strings.ReplaceAll(systemPromptTemplate, "{{SESSION_ID}}", sessionID)
}

// listSessions prints /nibster/index.md to stdout, or a placeholder if
// the index does not exist yet.
func listSessions(ctx context.Context, store memory.Store) error {
	doc, err := store.Fetch(ctx, indexPath)
	if errors.Is(err, memory.ErrNotFound) {
		fmt.Println("(no sessions yet)")
		return nil
	}
	if err != nil {
		return fmt.Errorf("read index: %w", err)
	}
	printDoc(doc.Body)
	return nil
}

// showSession prints /nibster/sessions/<id>.md to stdout. Validates id
// against the canonical session-ID shape so a path-like value (../foo,
// absolute paths, embedded slashes) cannot escape sessionsDir and read
// arbitrary documents from the store.
func showSession(ctx context.Context, store memory.Store, id string) error {
	if !validSessionID(id) {
		return setupErr("invalid session id %q (expected <YYYY-MM-DD-HHMMSS>-<slug>-<hex>)", id)
	}
	path := sessionsDir + "/" + id + ".md"
	doc, err := store.Fetch(ctx, path)
	if errors.Is(err, memory.ErrNotFound) {
		return fmt.Errorf("session %q not found", id)
	}
	if err != nil {
		return fmt.Errorf("read session: %w", err)
	}
	printDoc(doc.Body)
	return nil
}

// printDoc writes a memory document body to stdout, ensuring it ends
// with a newline so the shell prompt never lands mid-line.
func printDoc(body string) {
	fmt.Print(body)
	if !strings.HasSuffix(body, "\n") {
		fmt.Println()
	}
}
