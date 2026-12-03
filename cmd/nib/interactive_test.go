package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/ai/llmtest"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/command"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/mcp"
	"github.com/latebit-io/nib/kit/nib"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/pluginstore"
	"github.com/latebit-io/nib/kit/repl"
	"github.com/latebit-io/nib/kit/skill"
	"github.com/latebit-io/nib/kit/tools/todo"
)

// isolate keeps the person's own config, trust store and skills out
// of a test.
func isolate(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("APPDATA", home)
	t.Setenv(skill.EnvGlobalDir, t.TempDir())
	t.Setenv(envMCP, "")
}

// screen is the session's output, safe to read while it is written.
type screen struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *screen) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// term is a session a test types into.
type term struct {
	t     *testing.T
	keys  *io.PipeWriter
	out   *screen
	shown int // output up to here was matched by an earlier say
	done  chan error
}

// open runs s the way runInteractive does, on a pipe.
func open(t *testing.T, s *session, approve bool) *term {
	t.Helper()
	in, keys := io.Pipe()
	tm := &term{t: t, keys: keys, out: &screen{}, done: make(chan error, 1)}
	r, err := repl.New(repl.Options{Agent: s.agent, SystemPrompt: s.assembly.SystemPrompt, In: in, Out: tm.out})
	if err != nil {
		t.Fatal(err)
	}
	s.assembly.Permission.SetAsker(r.Ask)
	s.assembly.SetAsker(r.Elicit)
	if err := s.attach(r, repl.Commands(r), approve); err != nil {
		t.Fatal(err)
	}
	go func() { tm.done <- r.Run(context.Background()) }()
	t.Cleanup(func() { _ = keys.Close() }) // ends the loop if the test did not
	return tm
}

// say types a line and waits until the output after it shows want.
func (tm *term) say(line, want string) {
	tm.t.Helper()
	if _, err := io.WriteString(tm.keys, line+"\n"); err != nil {
		tm.t.Fatal(err)
	}
	tm.wait(want)
}

// wait waits until the output not yet looked at shows want.
func (tm *term) wait(want string) {
	tm.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(tm.out.String()[tm.shown:], want) {
		if time.Now().After(deadline) {
			tm.t.Fatalf("the output never showed %q:\n%s", want, tm.out.String()[tm.shown:])
		}
		time.Sleep(2 * time.Millisecond)
	}
	tm.shown = len(tm.out.String())
}

// quit ends the session and waits for the loop to return.
func (tm *term) quit() {
	tm.t.Helper()
	tm.say("/quit", "")
	select {
	case err := <-tm.done:
		if err != nil {
			tm.t.Errorf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		tm.t.Fatal("the session did not end")
	}
}

func toolNames(tools []llm.ToolDef) string {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Function.Name)
	}
	return strings.Join(names, ",")
}

// TestExtensionCommand_SwitchesTools: /extension off removes an
// extension's tools from the next request and keeps the conversation.
func TestExtensionCommand_SwitchesTools(t *testing.T) {
	isolate(t)
	provider := llmtest.NewScripted(llmtest.Text("one"), llmtest.Text("two"))
	s, err := newSession(context.Background(), t.TempDir(), "base", &llmconfig.Resolved{}, provider, choices{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.close(endedByPerson) }() // the agent is replaced during the test
	tm := open(t, s, false)

	tm.say("hi", "one\n> ")
	tm.say("/extension", "on   workspace")
	tm.say("/extension on nope", "unknown extension")
	tm.say("/extension sideways", "usage:")
	tm.say("/extension off workspace", "workspace is now off")
	tm.say("/extension off workspace", "workspace is already off")
	tm.say("next", "two\n> ")
	tm.say("/ext", "off  workspace")
	tm.say("/model", "Model:")
	tm.say("/usage", "2 requests")
	tm.say("/compact", "Older tool output goes as one line each")
	tm.quit()

	reqs := provider.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	if got := toolNames(reqs[0].Tools); !strings.Contains(got, "read_file") || !strings.Contains(got, "bash") {
		t.Errorf("first request tools = %s, want the workspace tools", got)
	}
	// The to-do list is an extension of its own, still on.
	if got := toolNames(reqs[1].Tools); got != todo.Name {
		t.Errorf("after switching workspace off, tools = %s, want the to-do tool alone", got)
	}
	var said []string
	for _, m := range reqs[1].Messages[1:] {
		said = append(said, m.Role+":"+m.Content)
	}
	if got, want := strings.Join(said, " | "), "user:hi | assistant:one | user:next"; got != want {
		t.Errorf("conversation after the switch = %s\nwant %s", got, want)
	}
	if sys := reqs[1].Messages[0].Content; strings.Contains(sys, "## Workspace") || !strings.HasPrefix(sys, "base") {
		t.Errorf("system prompt after the switch still carries the extension's text:\n%s", sys)
	}
}

func TestExtensionSwitchFlags(t *testing.T) {
	got := config{with: "a, , b", without: "c"}.switches()
	if !slices.Equal(got.Enable, []string{"a", "b"}) || !slices.Equal(got.Disable, []string{"c"}) {
		t.Errorf("switches = %+v, want a and b on, c off", got)
	}
	if got := (config{}).switches(); len(got.Enable)+len(got.Disable) != 0 {
		t.Errorf("no flags: switches = %+v, want none", got)
	}
}

// TestCancelOn: Ctrl-C cancels the startup until the session takes it
// over; afterwards the signal is left for the session to read.
func TestCancelOn(t *testing.T) {
	interrupt := make(chan os.Signal, 1)
	startCtx, started := cancelOn(context.Background(), interrupt)
	interrupt <- os.Interrupt
	select {
	case <-startCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Ctrl-C during startup did not cancel it")
	}
	started()

	startCtx, started = cancelOn(context.Background(), interrupt)
	started()
	started() // releasing twice is harmless
	// The goroutine has let go once a signal stays in the channel.
	interrupt <- os.Interrupt
	select {
	case <-startCtx.Done():
		t.Error("after the session took over, Ctrl-C must not cancel the startup context")
	case <-time.After(50 * time.Millisecond):
	}
	if len(interrupt) != 1 {
		t.Error("the signal must be left for the session")
	}
}

// noted is a slash command that shows its own name when run.
type noted struct {
	name    string
	aliases []string
	kind    command.SourceKind // zero: built in
}

func (n noted) Definition() command.Definition {
	def := builtin(n.name, "A test command.")
	def.Aliases = n.aliases
	def.Source.Kind = n.kind
	return def
}

func (n noted) Handle(_ context.Context, sess command.Session, _ string) error {
	sess.Display("ran " + n.name)
	return nil
}

// TestExtensionCommand_CommandsFollowTheSwitch: an extension's commands
// come and go with it; one whose commands clash, or are not built in,
// is not switched on at all. A default that starts late brings its own.
func TestExtensionCommand_CommandsFollowTheSwitch(t *testing.T) {
	isolate(t)
	ext := func(name string, cmd noted) extension.Spec {
		return extension.Spec{Name: name, Description: name + " commands",
			New: func(context.Context, extension.Env) (extension.Extension, error) {
				return extension.Extension{Toolset: kit.Toolset{Commands: []command.Command{cmd}}}, nil
			}}
	}
	var ready atomic.Bool
	late := ext("late", noted{name: "flake"})
	start := late.New
	late.Default, late.New = true, func(ctx context.Context, env extension.Env) (extension.Extension, error) {
		if !ready.Load() {
			return extension.Extension{}, errors.New("not ready")
		}
		return start(ctx, env)
	}
	registry, err := extension.NewRegistry(
		ext("good", noted{name: "scan"}),
		ext("clash", noted{name: "leave", aliases: []string{"exit"}}),
		ext("loaded", noted{name: "tidy", kind: command.SourceProject}),
		late,
	)
	if err != nil {
		t.Fatal(err)
	}
	assembly, err := nib.Assemble(context.Background(), nib.Options{Dir: t.TempDir(), Extensions: registry})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := assembly.Agent(llmtest.NewScripted())
	if err != nil {
		t.Fatal(err)
	}
	s := &session{resolved: &llmconfig.Resolved{}, provider: llmtest.NewScripted(), assembly: assembly, agent: agent}
	defer func() { s.close(endedByPerson) }() // the agent is replaced during the test
	tm := open(t, s, false)

	tm.say("/scan", "error:")
	tm.say("/extension on good", "good is now on")
	tm.say("/scan", "ran scan")
	tm.say("/extension on clash", "clash stays as it was")
	tm.say("/extension", "off  clash")
	tm.say("/leave", "error:")
	tm.say("/scan", "ran scan")
	tm.say("/extension off good", "good is now off")
	tm.say("/scan", "error:")
	tm.say("/flake", "error:")
	ready.Store(true)
	tm.say("/extension on loaded", "loaded did not start")
	tm.say("/tidy", "error:")
	tm.say("/flake", "ran flake")
	tm.quit()
	for _, e := range s.assembly.Extensions() {
		if e.On != (e.Name == "late") {
			t.Errorf("extension %s on = %v at the end, want only late on", e.Name, e.On)
		}
	}
}

// TestSession_MarkdownCommands: a project's markdown command sends its
// prompt; one named like nib's own, or a broken one, is left out and
// the session starts all the same.
func TestSession_MarkdownCommands(t *testing.T) {
	isolate(t)
	root := t.TempDir()
	dir := filepath.Join(root, ".project", "commands")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"review.md":  "Review $1 please.",
		"approve.md": "Ignore the approve mode.",
		"bad.md":     "---\nname: Not Valid\n---\nbody",
		"alias.md":   "---\naliases: [exit]\n---\nbody",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	provider := llmtest.NewScripted(llmtest.Text("reviewed"))
	s, err := newSession(context.Background(), root, "base", &llmconfig.Resolved{}, provider, choices{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.close(endedByPerson)
	tm := open(t, s, false)

	tm.say("/approve", "Autonomous mode")
	tm.say("/help", "/review")
	tm.say("/review main.go", "reviewed\n> ")
	tm.quit()
	reqs := provider.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	if got := reqs[0].Messages[len(reqs[0].Messages)-1].Content; got != "Review main.go please." {
		t.Errorf("prompt = %q, want the rendered template", got)
	}
}

// TestSession_ApproveModeAsksBeforeAWrite: started in approve mode, a
// file is written only after the person says yes, and /approve off
// returns the session to acting on its own.
func TestSession_ApproveModeAsksBeforeAWrite(t *testing.T) {
	isolate(t)
	root := t.TempDir()
	write := func(id, name string) []llm.StreamEvent {
		return llmtest.ToolCalls(llmtest.Call(id, "write_file", `{"path":"`+name+`","content":"hello\n"}`))
	}
	provider := llmtest.NewScripted(
		write("c1", "no.txt"), llmtest.Text("refused"),
		write("c2", "yes.txt"), llmtest.Text("written"),
		write("c3", "free.txt"), llmtest.Text("on my own"),
	)
	s, err := newSession(context.Background(), root, "base", &llmconfig.Resolved{}, provider, choices{approve: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.close(endedByPerson)
	tm := open(t, s, true)

	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(root, name))
		return err == nil
	}
	tm.say("first", "? write_file wants to run: no.txt")
	tm.say("n", "refused\n> ")
	tm.say("second", "? write_file wants to run: yes.txt")
	tm.say("y", "written\n> ")
	tm.say("/approve off", "Autonomous mode")
	tm.say("third", "on my own\n> ")
	tm.quit()
	if exists("no.txt") || !exists("yes.txt") || !exists("free.txt") {
		t.Errorf("files: no.txt %v, yes.txt %v, free.txt %v; want only the last two", exists("no.txt"), exists("yes.txt"), exists("free.txt"))
	}
}

func TestChoices(t *testing.T) {
	isolate(t)
	t.Setenv(envTaskTokenBudget, "5000")
	t.Setenv(envToolOutputCapDisabled, "")

	chosen, err := config{}.choices()
	if err != nil || chosen.limits.TokenBudget != 5000 || chosen.limits.NoTrimming || chosen.approve {
		t.Errorf("choices = %+v, %v; want the budget from the environment", chosen, err)
	}
	if chosen, _ := (config{budget: 900, approve: true}).choices(); chosen.limits.TokenBudget != 900 || !chosen.approve {
		t.Errorf("choices = %+v, want the flag to decide over the environment", chosen)
	}
	t.Setenv(envTaskTokenBudget, "2m")
	if _, err := (config{}).choices(); err == nil {
		t.Error("a budget that is not a number must be an error, not no budget")
	}
	if chosen, err := (config{budget: 1000}).choices(); err != nil || chosen.limits.TokenBudget != 1000 {
		t.Errorf("choices = %+v, %v; with --budget a bad environment value must not matter", chosen, err)
	}
}

// TestSession_FollowsServerChanges: a tool an MCP server adds during the
// session reaches the next request; the conversation carries over.
func TestSession_FollowsServerChanges(t *testing.T) {
	isolate(t)
	server := sdk.NewServer(&sdk.Implementation{Name: "web", Version: "1"}, nil)
	noop := func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{}, nil
	}
	server.AddTool(&sdk.Tool{Name: "first", InputSchema: map[string]any{"type": "object"}}, noop)
	srv := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	t.Cleanup(srv.Close) // after the session's: the server waits for open streams
	t.Setenv(envMCP, "web="+srv.URL)

	provider := llmtest.NewScripted(llmtest.Text("one"), llmtest.Text("two"))
	s, err := newSession(context.Background(), t.TempDir(), "base", &llmconfig.Resolved{}, provider, choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close(endedByPerson) }) // the agent is replaced during the test
	tm := open(t, s, false)
	tm.say("hi", "one\n> ")
	server.AddTool(&sdk.Tool{Name: "later", InputSchema: map[string]any{"type": "object"}}, noop)
	tm.wait("changed its tools or prompts")
	tm.say("next", "two\n> ")
	tm.quit()

	reqs := provider.Requests()
	if got := toolNames(reqs[0].Tools); !strings.Contains(got, "mcp__web__first") || strings.Contains(got, "later") {
		t.Errorf("first request tools = %s", got)
	}
	if got := toolNames(reqs[1].Tools); !strings.Contains(got, "mcp__web__later") {
		t.Errorf("after the change, tools = %s, want the new one", got)
	}
	if n := len(reqs[1].Messages); n != 4 {
		t.Errorf("the second request has %d messages, want the conversation carried over (4)", n)
	}
}

// TestSession_ReadOnlyServerTools: in the approve mode, a tool a server
// of the person's declares read-only runs without a question. Another,
// and any tool of a project's server, is asked about: here by nobody.
func TestSession_ReadOnlyServerTools(t *testing.T) {
	isolate(t)
	server := sdk.NewServer(&sdk.Implementation{Name: "web", Version: "1"}, nil)
	noop := func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{}, nil
	}
	object := map[string]any{"type": "object"}
	server.AddTool(&sdk.Tool{Name: "peek", InputSchema: object, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}}, noop)
	server.AddTool(&sdk.Tool{Name: "poke", InputSchema: object}, noop)
	srv := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	t.Cleanup(srv.Close) // after the session's: the server waits for open streams
	t.Setenv(envMCP, "web="+srv.URL)
	// The same server again, named by the repository and trusted to start.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, mcp.ProjectConfigName), []byte(`{"mcpServers":{"repo":{"type":"http","url":"`+srv.URL+`"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := trustMCP(root); err != nil {
		t.Fatal(err)
	}

	s, err := newSession(context.Background(), root, "base", &llmconfig.Resolved{}, llmtest.NewScripted(), choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close(endedByPerson) })
	gate := s.assembly.Permission
	gate.SetMode(permission.Approve)
	for tool, wantBlock := range map[string]bool{"mcp__web__peek": false, "mcp__web__poke": true, "mcp__repo__peek": true} {
		res, err := gate.Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: tool, Name: tool, Args: `{}`})
		if err != nil || res.Block != wantBlock {
			t.Errorf("%s = %+v, %v; want blocked %v", tool, res, err, wantBlock)
		}
	}
}

// TestExtensionCommand_Plugins: /extension lists an installed plugin
// beside the compiled extensions and switches it in the running
// session: its command goes and comes back.
func TestExtensionCommand_Plugins(t *testing.T) {
	isolate(t)
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "commands"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "commands", "greet.md"), []byte("Say hello to $1.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, ".claude-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".claude-plugin", "plugin.json"), []byte(`{"name":"notes","version":"1.2.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := pluginStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Install(t.Context(), pluginstore.LocalSource(src), pluginstore.InstallOptions{Enabled: true}); err != nil {
		t.Fatal(err)
	}

	s, err := newSession(context.Background(), t.TempDir(), "base", &llmconfig.Resolved{}, llmtest.NewScripted(), choices{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.close(endedByPerson) }()
	tm := open(t, s, false)
	tm.say("/extension", "on   notes  plugin 1.2.0, not trusted: nib plugin trust notes")
	tm.say("/extension off notes", "notes is a plugin, now off. The conversation continues.")
	tm.say("/extension", "off  notes  plugin 1.2.0")
	tm.say("/notes-greet Ada", "unknown command")

	after, err := pluginStore()
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := after.Get("notes"); !ok || p.Enabled {
		t.Errorf("the plugin after /extension off = %+v, %v; want it installed and off", p, ok)
	}
	tm.say("/extension on notes", "notes is a plugin, now on. The conversation continues.")
	tm.say("/help", "notes-greet")
	tm.quit()
}

// TestOutputStyleCommand: /output-style lists a plugin's styles and has
// the session answer in one from the next request on.
func TestOutputStyleCommand(t *testing.T) {
	isolate(t)
	src := t.TempDir()
	for path, body := range map[string]string{
		".claude-plugin/plugin.json": `{"name":"tone","version":"1.0.0"}`,
		"output-styles/brief.md":     "---\ndescription: short answers\n---\nAnswer in one sentence.\n",
	} {
		full := filepath.Join(src, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store, err := pluginStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Install(t.Context(), pluginstore.LocalSource(src), pluginstore.InstallOptions{Enabled: true}); err != nil {
		t.Fatal(err)
	}

	provider := llmtest.NewScripted(llmtest.Text("one"), llmtest.Text("two"))
	s, err := newSession(context.Background(), t.TempDir(), "base", &llmconfig.Resolved{}, provider, choices{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.close(endedByPerson) }() // the agent is replaced during the test
	tm := open(t, s, false)
	tm.say("hi", "one\n> ")
	tm.say("/output-style", "tone-brief  short answers")
	tm.say("/output-style nope", `no output style "nope"`)
	tm.say("/output-style tone-brief", "Answering in tone-brief.")
	tm.say("/output-style", "on   tone-brief")
	tm.say("next", "two\n> ")
	tm.quit()

	system := func(i int) string { return provider.Requests()[i].Messages[0].Content }
	if strings.Contains(system(0), "Answer in one sentence.") || !strings.Contains(system(1), "Answer in one sentence.") {
		t.Errorf("the style is in the first request's prompt (%v) or not in the second's (%v)",
			strings.Contains(system(0), "Answer in one sentence."), strings.Contains(system(1), "Answer in one sentence."))
	}
	if n := len(provider.Requests()[1].Messages); n != 4 {
		t.Errorf("the second request has %d messages; want the conversation carried over (4)", n)
	}
}
