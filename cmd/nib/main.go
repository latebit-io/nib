// Command nib is the default assembly of kit blocks.
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/kit/budget"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/nib"
)

//go:embed prompt.md
var systemPrompt string

// debugLogName is the debug log's file name.
const debugLogName = brand.Name + "-debug.log"

// debugUsage is the --debug flag's help text.
const debugUsage = "Debug logging to <user-cache-dir>/" + brand.ConfigDirName + "/" + debugLogName

// setupError is a setup failure, exit code 2.
type setupError struct{ err error }

// Error implements error.
func (e setupError) Error() string { return e.err.Error() }

// Unwrap returns the error the failure wraps.
func (e setupError) Unwrap() error { return e.err }

// errNoCredentials marks a [setupError] for a profile without credentials.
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
	fmt.Fprintln(os.Stderr, failure(err))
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
	plugins bool
	with    string
	without string
	approve bool
	budget  int
	debug   bool
	toad    bool
}

// interactive reports whether no flag asked for another mode.
func (c config) interactive() bool {
	return c.message == "" && !c.plugins
}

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
	if c.approve && !c.interactive() {
		return errors.New("--approve needs a session: a single run has nobody to ask")
	}
	if c.toad && !c.interactive() {
		return errors.New("--toad opens a session: it cannot go with -m or --plugins")
	}
	return nil
}

// choices merges configuration, environment and flags; later ones win.
func (c config) choices() (choices, error) {
	chosen := choices{switches: configuredSwitches().Then(c.switches()), approve: c.approve}
	// The environment is read only without the flag.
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

// switches returns the extension switches from this run's flags.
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
	flag.StringVar(&c.root, "root", "", "The project directory (default: cwd)")
	flag.BoolVar(&c.plugins, "plugins", false, "Print the wired plug-in manifest (provider, plugins, tools, commands) and exit")
	flag.StringVar(&c.with, "with", "", "Extensions to switch on for this run, comma-separated")
	flag.StringVar(&c.without, "without", "", "Extensions to switch off for this run, comma-separated")
	flag.BoolVar(&c.approve, "approve", false, "Start the session in approve mode: ask before each command and file change")
	flag.IntVar(&c.budget, "budget", 0, "End the session's runs once this many tokens are used (default: "+envTaskTokenBudget+", else none)")
	flag.BoolVar(&c.debug, "debug", false, debugUsage)
	flag.BoolVar(&c.toad, "toad", false, "Open the session in Toad, the terminal front end, in place of nib's own")
	flag.Parse()
	return c
}

func run() error {
	// Subcommands are dispatched before flag parsing.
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
		case "llm":
			return runLLM(os.Args[2:])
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
	// Settings are checked before anything starts.
	chosen, err := cfg.choices()
	if err != nil {
		return setupErr("%v", err)
	}
	if cfg.toad {
		return runToad(cfg, root)
	}
	if !cfg.plugins {
		if cfg.message, err = messageFrom(cfg.message, os.Stdin); err != nil {
			return err
		}
	}

	// An interactive session takes Ctrl-C itself.
	signals := []os.Signal{syscall.SIGTERM, syscall.SIGHUP}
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
	// Ctrl-C cancels the startup until the session runs.
	startCtx, started := cancelOn(ctx, interrupt)
	defer started()

	ensureMemory(startCtx)
	switch {
	case cfg.plugins:
		return printPlugins(ctx, root, chosen)
	case cfg.interactive():
		return runInteractive(ctx, startCtx, started, root, chosen, interrupt)
	default:
		return runAgent(ctx, root, cfg.message, chosen, cfg.output == outputJSON)
	}
}

// cancelOn returns a context that interrupt cancels until release.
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
	// release waits until the goroutine has stopped reading interrupt.
	return startCtx, sync.OnceFunc(func() {
		close(released)
		<-gone
	})
}

// hidden reports a character that shows nothing or moves others.
func hidden(c rune) bool {
	return !unicode.IsPrint(c) || c == '\u2800' || c == '\U0001d159' ||
		unicode.In(c, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// padding matches spaces enough to push text out of view.
var padding = regexp.MustCompile(` {8,}`)

// quote is [strconv.Quote] with blank characters and padding escaped too.
func quote(text string) string {
	var b strings.Builder
	for _, c := range strconv.Quote(text) {
		if hidden(c) {
			b.WriteString(strings.Trim(strconv.QuoteRuneToASCII(c), "'"))
		} else {
			b.WriteRune(c)
		}
	}
	return padding.ReplaceAllStringFunc(b.String(), func(spaces string) string { return strings.Repeat(`\x20`, len(spaces)) })
}

// printable replaces text's unprintable characters and indents its later lines.
func printable(text string) string {
	text = strings.Map(func(c rune) rune {
		if c != '\n' && hidden(c) {
			return ' '
		}
		return c
	}, text)
	return strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "\n  ")
}

// failure is the text that reports err on stderr.
func failure(err error) string { return printable(fmt.Sprintf("error: %v", err)) }

// warn reports a survivable problem on stderr and slog.
func warn(what string, err error) {
	fmt.Fprintln(os.Stderr, printable(fmt.Sprintf("warning: %s: %v", what, err)))
	slog.Warn(what, "err", err)
}

// setupLogging configures slog; debug writes a per-user cache file.
func setupLogging(debug bool) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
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

// openDebugLog opens name, truncated, in nib's cache directory.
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

// resolveRoot returns override when set, otherwise the working directory.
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

// parseRooted parses --root and --debug and sets up logging.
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

// rootArg is a printed command's --root argument, or "".
func rootArg(root string) string {
	if wd, err := os.Getwd(); err == nil && wd == root {
		return ""
	}
	return "--root " + shellQuote(root) + " "
}

// shellQuote quotes s for a POSIX shell when needed.
func shellQuote(s string) string {
	plain := s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_./:@+,=", r)
	})
	if plain {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// credentialHint says how to supply the resolved profile's credentials.
func credentialHint(r *llmconfig.Resolved, root string) string {
	switch {
	case misnamed(r):
		return fmt.Sprintf("rename the profile %s in llm.json: nib login refuses that name", r.Profile)
	case r != nil && r.OAuthProvider != "":
		return "run " + loginHint(root, r.Profile)
	}
	cfgPath := llmconfig.GlobalConfigPath()
	if cfgPath == "" {
		cfgPath = "~/." + brand.Name + "/llm.json"
	}
	if named(r) && savedKeyHidden(root, r.Profile) {
		return hiddenKeyHint(r)
	}
	if named(r) && r.APIKeyEnv != "" {
		return fmt.Sprintf("run %s, or set %s.%s", loginHint(root, r.Profile), r.APIKeyEnv, sharedKeyNote(r))
	}
	if r != nil && r.APIKeyEnv != "" {
		return fmt.Sprintf("set %s or configure %s", r.APIKeyEnv, cfgPath)
	}
	return fmt.Sprintf("set LLM_API_KEY or configure %s", cfgPath)
}
