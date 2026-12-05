package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmtest"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/command"
	"github.com/latebit-io/nib/kit/internal/jsonrpc"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/tools/todo"
)

// seen is one session/update as the editor got it.
type seen struct {
	SessionUpdate string                  `json:"sessionUpdate"`
	Content       any                     `json:"content"`
	ToolCallID    string                  `json:"toolCallId"`
	Title         string                  `json:"title"`
	Kind          string                  `json:"kind"`
	Status        string                  `json:"status"`
	CurrentModeID string                  `json:"currentModeId"`
	Commands      []struct{ Name string } `json:"availableCommands"`
}

// client is the editor's side of a connection under test.
type client struct {
	t    *testing.T
	conn *jsonrpc.Conn

	mu      sync.Mutex
	updates []seen
	raw     []string // each update's JSON
	asked   []permissionParams
	answer  string            // the option chosen at each question; "" cancels
	files   map[string]string // the editor's buffers
}

// connect serves cfg to an editor with caps, already initialized.
func connect(t *testing.T, cfg Config, caps string) *client {
	t.Helper()
	fromEditor, toServer := io.Pipe()
	fromServer, toEditor := io.Pipe()
	served := make(chan error, 1)
	go func() { served <- Serve(context.Background(), fromEditor, toEditor, cfg) }()

	e := &client{t: t, files: map[string]string{}, answer: optionAllow}
	e.conn = jsonrpc.New(fromServer, toServer, jsonrpc.Options{Name: "editor", Framing: jsonrpc.Lines, Block: true})
	e.conn.OnNotification("session/update", func(raw json.RawMessage) {
		var p struct {
			Update json.RawMessage `json:"update"`
		}
		var u seen
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Errorf("update %s: %v", raw, err)
			return
		}
		if err := json.Unmarshal(p.Update, &u); err != nil {
			t.Errorf("update %s: %v", raw, err)
			return
		}
		e.mu.Lock()
		e.updates, e.raw = append(e.updates, u), append(e.raw, string(p.Update))
		e.mu.Unlock()
	})
	e.conn.OnRequest("session/request_permission", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p permissionParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		e.mu.Lock()
		e.asked = append(e.asked, p)
		answer := e.answer
		e.mu.Unlock()
		var res permissionResult
		res.Outcome.Outcome, res.Outcome.OptionID = "selected", answer
		if answer == "" {
			res.Outcome.Outcome = "cancelled"
		}
		return res, nil
	})
	e.conn.OnRequest("fs/read_text_file", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p readFileParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		text, ok := e.files[p.Path]
		if !ok {
			return nil, &jsonrpc.Error{Code: CodeNotFound, Message: "no such file"}
		}
		return readFileResult{Content: text}, nil
	})
	e.conn.OnRequest("fs/write_text_file", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p writeFileParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		e.files[p.Path] = p.Content
		return struct{}{}, nil
	})
	e.conn.Start()
	t.Cleanup(func() {
		e.conn.Close()
		select {
		case err := <-served:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return after the editor hung up")
		}
	})
	if caps != "" {
		var res initializeResult
		e.call("initialize", json.RawMessage(`{"protocolVersion":1,"clientCapabilities":`+caps+`}`), &res)
	}
	return e
}

// try sends a request and returns its error.
func (e *client) try(method string, params, result any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := e.conn.Call(ctx, method, params)
	if err != nil || result == nil {
		return err
	}
	return json.Unmarshal(raw, result)
}

// call is try for a request that must succeed.
func (e *client) call(method string, params, result any) {
	e.t.Helper()
	if err := e.try(method, params, result); err != nil {
		e.t.Fatalf("%s: %v", method, err)
	}
}

// code is the JSON-RPC error code of err, or 0.
func code(err error) int {
	if e, ok := errors.AsType[*jsonrpc.Error](err); ok {
		return e.Code
	}
	return 0
}

// open starts a session in dir and returns its id.
func (e *client) open(dir string) string {
	e.t.Helper()
	var res newSessionResult
	e.call("session/new", newSessionParams{Cwd: dir}, &res)
	return res.SessionID
}

// prompt sends text and returns why the turn stopped.
func (e *client) prompt(session, text string) StopReason {
	e.t.Helper()
	return e.promptBlocks(session, []ContentBlock{*textBlock(text)})
}

// promptBlocks sends blocks and returns why the turn stopped.
func (e *client) promptBlocks(session string, blocks []ContentBlock) StopReason {
	e.t.Helper()
	var res promptResult
	e.call("session/prompt", promptParams{SessionID: session, Prompt: blocks}, &res)
	return res.StopReason
}

// snapshot is the updates so far.
func (e *client) snapshot() ([]seen, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]seen(nil), e.updates...), strings.Join(e.raw, "\n")
}

// said is the text of the agent's message chunks so far.
func (e *client) said() string { return e.streamed(updateMessage) }

// streamed is the text of the chunks of one kind so far.
func (e *client) streamed(kind string) string {
	updates, _ := e.snapshot()
	var b strings.Builder
	for _, u := range updates {
		if c, ok := u.Content.(map[string]any); ok && u.SessionUpdate == kind {
			text, _ := c["text"].(string) // not a text block: nothing to add
			b.WriteString(text)
		}
	}
	return b.String()
}

// until waits for ok to hold of the updates.
func (e *client) until(what string, ok func(updates []seen) bool) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		updates, raw := e.snapshot()
		if ok(updates) {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("never saw %s; updates:\n%s", what, raw)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// find returns the first update of kind for a tool call, if any.
func find(updates []seen, kind, id string) (seen, bool) {
	for _, u := range updates {
		if u.SessionUpdate == kind && u.ToolCallID == id {
			return u, true
		}
	}
	return seen{}, false
}

type noArgs struct{}

// host opens sessions on one agent, and keeps the last one opened.
type host struct {
	t       *testing.T
	agent   *kit.Agent
	opts    SessionOptions
	setup   func(*Session)
	session *Session
}

func (h *host) open(_ context.Context, req OpenRequest) (*Session, error) {
	opts := h.opts
	opts.Client, opts.Agent, opts.SystemPrompt = req.Client, h.agent, "sys"
	s, err := NewSession(opts)
	if err != nil {
		return nil, err
	}
	if h.setup != nil {
		h.setup(s)
	}
	h.session = s
	return s, nil
}

func newAgent(t *testing.T, provider llm.Provider, set kit.Toolset) *kit.Agent {
	t.Helper()
	ag, err := kit.New(kit.Config{Provider: provider, SystemPrompt: "sys", Toolset: set})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ag.Close)
	return ag
}

// TestServe_Handshake: initialize answers version 1 and offers a
// terminal sign-in only to an editor that can run it; a session needs
// initialize first, an absolute directory, and a sign-in when asked.
func TestServe_Handshake(t *testing.T) {
	needsLogin := false
	h := &host{t: t, agent: newAgent(t, llmtest.NewScripted(), kit.Toolset{})}
	cfg := Config{
		Info:        Implementation{Name: "nib", Version: "test"},
		AuthMethods: []AuthMethod{{ID: "login", Name: "Sign in", Type: AuthTerminal, Args: []string{"login", "p"}}},
		Open: func(ctx context.Context, req OpenRequest) (*Session, error) {
			if needsLogin {
				return nil, errors.Join(ErrAuthRequired, errors.New("run nib login"))
			}
			return h.open(ctx, req)
		},
	}
	e := connect(t, cfg, "")
	if err := e.try("session/new", newSessionParams{Cwd: t.TempDir()}, nil); code(err) != jsonrpc.CodeInvalidRequest {
		t.Errorf("session/new before initialize: %v; want invalid request", err)
	}
	var plain, terminal initializeResult
	e.call("initialize", json.RawMessage(`{"protocolVersion":7,"clientCapabilities":{}}`), &plain)
	if caps := plain.AgentCapabilities.PromptCapabilities; !caps.Image || !caps.EmbeddedContext {
		t.Errorf("prompt capabilities = %+v; want images and embedded context", caps)
	}
	if plain.ProtocolVersion != ProtocolVersion || plain.AuthMethods == nil || len(plain.AuthMethods) != 0 || plain.AgentInfo.Name != "nib" {
		t.Errorf("initialize = %+v; want version 1, no sign-in methods, the agent's name", plain)
	}
	e.call("initialize", json.RawMessage(`{"protocolVersion":1,"clientCapabilities":{"auth":{"terminal":true}}}`), &terminal)
	if len(terminal.AuthMethods) != 1 || terminal.AuthMethods[0].Args[1] != "p" {
		t.Errorf("auth methods = %+v; want the terminal sign-in", terminal.AuthMethods)
	}
	if err := e.try("session/new", newSessionParams{Cwd: "relative"}, nil); code(err) != jsonrpc.CodeInvalidParams {
		t.Errorf("a relative cwd: %v; want invalid params", err)
	}
	needsLogin = true
	if err := e.try("session/new", newSessionParams{Cwd: t.TempDir()}, nil); code(err) != CodeAuthRequired || !strings.Contains(err.Error(), "nib login") {
		t.Errorf("without a sign-in: %v; want auth required with the hint", err)
	}
	if err := e.try("session/prompt", promptParams{SessionID: "nope"}, nil); code(err) != CodeNotFound {
		t.Errorf("an unknown session: %v; want not found", err)
	}
	if err := e.try("session/load", sessionParams{SessionID: "x"}, nil); code(err) != jsonrpc.CodeMethodNotFound {
		t.Errorf("session/load: %v; want method not found", err)
	}
}

// tinyPNG is a one-pixel PNG.
func tinyPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestServe_Conversation: a prompt streams the answer and ends the
// turn; the next one continues the conversation; what the editor
// attached, images included, is part of the message; a closed session is gone.
func TestServe_Conversation(t *testing.T) {
	provider := llmtest.NewScripted(llmtest.Text("hel", "lo"), llmtest.Text("again"), llmtest.Text("seen"))
	closed := 0
	h := &host{t: t, agent: newAgent(t, provider, kit.Toolset{}), opts: SessionOptions{OnClose: func() { closed++ }}}
	e := connect(t, Config{Open: h.open}, "{}")
	id := e.open(t.TempDir())

	if got := e.prompt(id, "hi"); got != EndTurn || e.said() != "hello" {
		t.Errorf("first prompt = %s, said %q; want end_turn and hello", got, e.said())
	}
	var res promptResult
	e.call("session/prompt", promptParams{SessionID: id, Prompt: []ContentBlock{
		*textBlock("look at"), {Type: "resource_link", URI: "file:///p/a.go", Name: "a.go"},
		{Type: "resource", Resource: &Resource{URI: "file:///p/b.go", Text: "package b"}},
		// Labelled as editors sometimes do; the bytes say what it is.
		{Type: "image", MimeType: "image/jpg", Data: tinyPNG(t)},
	}}, &res)
	if res.StopReason != EndTurn || e.said() != "helloagain" {
		t.Errorf("second prompt = %s, said %q", res.StopReason, e.said())
	}
	reqs := provider.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	var said []string
	for _, m := range reqs[1].Messages {
		said = append(said, m.Role+":"+m.Content)
	}
	want := "system:sys | user:hi | assistant:hello | user:look at\n\n[a.go](file:///p/a.go)\n\nAttached: file:///p/b.go\n```\npackage b\n```"
	if got := strings.Join(said, " | "); got != want {
		t.Errorf("second request = %s\nwant %s", got, want)
	}
	if sent := reqs[1].Messages[len(reqs[1].Messages)-1]; len(sent.Images) != 1 || sent.Images[0].MediaType != "image/png" {
		t.Errorf("the image was sent as %+v; want the editor's PNG", sent.Images)
	}
	// A picture alone is a prompt; one that cannot be shown is refused.
	if got := e.promptBlocks(id, []ContentBlock{{Type: "image", MimeType: "image/png", Data: tinyPNG(t)}}); got != EndTurn {
		t.Errorf("a prompt of an image alone = %s; want end_turn", got)
	}
	for name, block := range map[string]ContentBlock{
		"no data":        {Type: "image", MimeType: "image/png"},
		"not an image":   {Type: "image", MimeType: "image/png", Data: []byte("%PDF-1.4")},
		"no text at all": *textBlock(""),
	} {
		if err := e.try("session/prompt", promptParams{SessionID: id, Prompt: []ContentBlock{block}}, nil); code(err) != jsonrpc.CodeInvalidParams {
			t.Errorf("%s: %v; want invalid params", name, err)
		}
	}

	e.call("session/close", sessionParams{SessionID: id}, nil)
	e.call("session/close", sessionParams{SessionID: id}, nil)
	if closed != 1 {
		t.Errorf("the host's part was released %d times, want once", closed)
	}
	if err := e.try("session/prompt", promptParams{SessionID: id, Prompt: []ContentBlock{*textBlock("more")}}, nil); code(err) != CodeNotFound {
		t.Errorf("a prompt to a closed session: %v; want not found", err)
	}
}

// TestServe_ToolCalls: a tool call is shown when it starts and when it
// ends, with its output; in approve mode the person is asked under the
// same call, and a refusal keeps the tool from running.
func TestServe_ToolCalls(t *testing.T) {
	ran := 0
	touch := agent.NewTool("touch", "Changes something.", func(context.Context, noArgs) (string, error) {
		ran++
		return "touched", nil
	})
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(llmtest.Call("c1", "touch", `{"path":"a.go"}`)), llmtest.Text("done"),
		llmtest.ToolCalls(llmtest.Call("c2", "touch", `{}`)), llmtest.Text("refused"),
	)
	gate := permission.New()
	gate.Register("touch", func(string) permission.Check {
		return permission.Check{Detail: "a.go", Reason: "it changes a.go", Preview: func() string { return "-old\n+new" }}
	})
	gate.SetMode(permission.Approve)
	h := &host{t: t, agent: newAgent(t, provider, kit.Toolset{Tools: []kit.Tool{touch}, Hooks: gate.Hooks()}),
		opts:  SessionOptions{Describe: func(name, _ string) View { return View{Title: "Touch a.go", Kind: KindEdit} }},
		setup: func(s *Session) { gate.SetAsker(s.Ask) }}
	e := connect(t, Config{Open: h.open}, "{}")
	id := e.open(t.TempDir())

	if got := e.prompt(id, "do it"); got != EndTurn || ran != 1 {
		t.Fatalf("prompt = %s, the tool ran %d times; want end_turn and once", got, ran)
	}
	updates, raw := e.snapshot()
	started, ok := find(updates, updateToolCall, "c1")
	if !ok || started.Title != "Touch a.go" || started.Kind != "edit" || started.Status != statusPending {
		t.Errorf("tool_call = %+v; want the described call, pending\n%s", started, raw)
	}
	if !strings.Contains(raw, `"rawInput":{"path":"a.go"}`) {
		t.Errorf("the call's arguments were not sent:\n%s", raw)
	}
	if ended, ok := find(updates, updateToolDone, "c1"); !ok || ended.Status != statusCompleted || !strings.Contains(raw, `"text":"touched"`) {
		t.Errorf("tool_call_update = %+v; want completed with the output\n%s", ended, raw)
	}
	e.mu.Lock()
	asked := e.asked
	e.answer = optionReject
	e.mu.Unlock()
	if len(asked) != 1 || asked[0].ToolCall.ToolCallID != "c1" || len(asked[0].Options) != 3 {
		t.Fatalf("questions = %+v; want one, under call c1, with three answers", asked)
	}
	if content, err := json.Marshal(asked[0].ToolCall.Content); err != nil || !strings.Contains(string(content), "it changes a.go") || !strings.Contains(string(content), "+new") {
		t.Errorf("the question shows %s, %v; want the reason and the preview", content, err)
	}

	if got := e.prompt(id, "again"); got != EndTurn || ran != 1 {
		t.Errorf("after a refusal: %s, the tool ran %d times; want it not to run again", got, ran)
	}
	if !strings.HasSuffix(e.said(), "refused") {
		t.Errorf("said %q; want the model's answer to the refusal", e.said())
	}
	updates, raw = e.snapshot()
	if ended, ok := find(updates, updateToolDone, "c2"); !ok || ended.Status != statusFailed {
		t.Errorf("the refused call = %+v; want it shown as failed, not left pending\n%s", ended, raw)
	}
}

// TestServe_Cancel: session/cancel stops the run and the prompt answers
// cancelled, not an error; the conversation goes on after.
func TestServe_Cancel(t *testing.T) {
	slow := agent.NewTool("slow", "Waits.", func(ctx context.Context, _ noArgs) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	provider := llmtest.NewScripted(llmtest.ToolCalls(llmtest.Call("c1", "slow", `{}`)), llmtest.Text("back"))
	h := &host{t: t, agent: newAgent(t, provider, kit.Toolset{Tools: []kit.Tool{slow}})}
	e := connect(t, Config{Open: h.open}, "{}")
	id := e.open(t.TempDir())

	stopped := make(chan StopReason, 1)
	go func() { stopped <- e.prompt(id, "wait") }()
	e.until("the slow call", func(updates []seen) bool { _, ok := find(updates, updateToolCall, "c1"); return ok })
	if err := e.try("session/prompt", promptParams{SessionID: id, Prompt: []ContentBlock{*textBlock("too")}}, nil); code(err) != jsonrpc.CodeInvalidRequest {
		t.Errorf("a second prompt during the first: %v; want invalid request", err)
	}
	if err := e.conn.Notify("session/cancel", sessionParams{SessionID: id}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-stopped:
		if got != Cancelled {
			t.Errorf("stop reason = %s, want cancelled", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the prompt did not end after session/cancel")
	}
	if got := e.prompt(id, "still there?"); got != EndTurn || e.said() != "back" {
		t.Errorf("after the cancel: %s, said %q; want the conversation to go on", got, e.said())
	}
}

// note is a slash command that shows its arguments.
type note struct{}

func (note) Definition() command.Definition {
	return command.Definition{Name: "note", Description: "Shows a note.", Source: command.Source{Kind: command.SourceBuiltin}}
}

func (note) Handle(_ context.Context, sess command.Session, args string) error {
	if args == "bad" {
		return errors.New("no such note")
	}
	sess.Display("noted " + args)
	return nil
}

// TestServe_CommandsAndModes: the editor is told the commands; one runs
// without the model, an unknown slash goes to it; a mode chosen in the
// editor reaches the host, and one the host switches reaches the editor.
func TestServe_CommandsAndModes(t *testing.T) {
	provider := llmtest.NewScripted(llmtest.Text("a path"), llmtest.Text("fresh"))
	var chosen []string
	h := &host{t: t, agent: newAgent(t, provider, kit.Toolset{}),
		opts: SessionOptions{
			Modes:  []Mode{{ID: "auto", Name: "Autonomous"}, {ID: "approve", Name: "Approve"}},
			Mode:   "auto",
			OnMode: func(id string) { chosen = append(chosen, id) },
			OnStop: func(_ context.Context, answer string, _ bool) string { return "" },
		},
		setup: func(s *Session) {
			reg := command.NewRegistry()
			if _, err := reg.RegisterAll(append(Commands(s), note{})...); err != nil {
				t.Fatal(err)
			}
			s.SetCommands(reg)
		}}
	e := connect(t, Config{Open: h.open}, "{}")
	var opened newSessionResult
	e.call("session/new", newSessionParams{Cwd: t.TempDir()}, &opened)
	id := opened.SessionID
	if opened.Modes == nil || opened.Modes.CurrentModeID != "auto" || len(opened.ConfigOptions) != 1 || opened.ConfigOptions[0].Category != "mode" {
		t.Errorf("session/new = %+v; want the modes, and the same as an option", opened)
	}
	e.until("the commands", func(updates []seen) bool {
		for _, u := range updates {
			if u.SessionUpdate == updateCommands && len(u.Commands) == 2 {
				return true
			}
		}
		return false
	})

	if got := e.prompt(id, "/note this"); got != EndTurn || e.said() != "noted this\n\n" {
		t.Errorf("/note = %s, said %q; want it shown without the model", got, e.said())
	}
	// A command runs with an image attached; the image is not used, and said so.
	if got := e.promptBlocks(id, []ContentBlock{*textBlock("/note pic"), {Type: "image", MimeType: "image/png", Data: tinyPNG(t)}}); got != EndTurn || !strings.Contains(e.said(), "noted pic") || !strings.Contains(e.said(), "1 image(s) not sent") {
		t.Errorf("/note with an image = %s, said %q; want the command run and the image named as not sent", got, e.said())
	}
	if got := e.prompt(id, "/note bad"); got != EndTurn || !strings.Contains(e.said(), `error: command "note": no such note`) {
		t.Errorf("a failing command = %s, said %q; want its error shown", got, e.said())
	}
	if len(provider.Requests()) != 0 {
		t.Errorf("the model was asked %d times; want none for commands", len(provider.Requests()))
	}
	if got := e.prompt(id, "/etc/hosts is odd"); got != EndTurn || !strings.HasSuffix(e.said(), "a path") {
		t.Errorf("an unknown slash = %s, said %q; want it sent to the model", got, e.said())
	}
	e.prompt(id, "/clear")
	e.prompt(id, "new start")
	if reqs := provider.Requests(); len(reqs) != 2 || len(reqs[1].Messages) != 2 {
		t.Errorf("after /clear the model saw %+v; want the system prompt and the new message only", reqs)
	}

	e.call("session/set_mode", setModeParams{SessionID: id, ModeID: "approve"}, nil)
	var set setConfigResult
	e.call("session/set_config_option", json.RawMessage(`{"sessionId":"`+id+`","configId":"mode","value":"auto"}`), &set)
	if strings.Join(chosen, ",") != "approve,auto" || len(set.ConfigOptions) != 1 || set.ConfigOptions[0].CurrentValue != "auto" {
		t.Errorf("chosen = %v, options = %+v; want both choices applied", chosen, set.ConfigOptions)
	}
	for _, bad := range []string{`"modeId":"nope"`, `"modeId":""`} {
		if err := e.try("session/set_mode", json.RawMessage(`{"sessionId":"`+id+`",`+bad+`}`), nil); code(err) != jsonrpc.CodeInvalidParams {
			t.Errorf("set_mode %s: %v; want invalid params", bad, err)
		}
	}
	h.session.Post(func() { h.session.SetMode("approve") })
	e.until("the host's mode", func(updates []seen) bool {
		for _, u := range updates {
			if u.SessionUpdate == updateMode && u.CurrentModeID == "approve" {
				return true
			}
		}
		return false
	})
	if strings.Join(chosen, ",") != "approve,auto,approve" {
		t.Errorf("chosen = %v; want the host's switch applied through OnMode too", chosen)
	}
}

// TestSession_PostedWork: a prompt waits for posted work and is not
// refused; cancelled while it waits, it answers cancelled and never
// runs; work posted from many sides at once is all run.
func TestSession_PostedWork(t *testing.T) {
	provider := llmtest.NewScripted(llmtest.Text("hello"))
	h := &host{t: t, agent: newAgent(t, provider, kit.Toolset{})}
	e := connect(t, Config{Open: h.open}, "{}")
	id := e.open(t.TempDir())

	hold, held := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(hold) })
	defer letGo() // a failed check below must not leave the session held
	go h.session.Post(func() { close(held); <-hold })
	<-held
	type answer struct {
		reason StopReason
		err    error
	}
	prompting := func() bool {
		h.session.state.Lock()
		defer h.session.state.Unlock()
		return h.session.prompting
	}
	ask := func(text string) chan answer {
		answered := make(chan answer, 1)
		go func() {
			var res promptResult
			err := e.try("session/prompt", promptParams{SessionID: id, Prompt: []ContentBlock{*textBlock(text)}}, &res)
			answered <- answer{res.StopReason, err}
		}()
		// A cancel sent before the session has the prompt would do nothing.
		for start := time.Now(); !prompting(); time.Sleep(time.Millisecond) {
			if time.Since(start) > 5*time.Second {
				t.Fatal("the prompt never reached the session")
			}
		}
		select {
		case got := <-answered:
			t.Fatalf("the prompt ended (%+v) while posted work had the session", got)
		case <-time.After(50 * time.Millisecond):
		}
		return answered
	}

	dropped := ask("never mind")
	if err := e.conn.Notify("session/cancel", sessionParams{SessionID: id}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-dropped:
		if got.err != nil || got.reason != Cancelled {
			t.Errorf("a prompt cancelled while it waited = %+v; want cancelled", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a prompt cancelled while it waited did not answer")
	}

	kept := ask("hi")
	letGo()
	if got := <-kept; got.err != nil || got.reason != EndTurn || e.said() != "hello" {
		t.Errorf("the prompt after posted work: %+v, said %q; want it answered", got, e.said())
	}
	if n := len(provider.Requests()); n != 1 {
		t.Errorf("the model was asked %d times; want once, not for the cancelled prompt", n)
	}

	var ran atomic.Int32
	var posters sync.WaitGroup
	for range 50 {
		posters.Go(func() { h.session.Post(func() { ran.Add(1) }) })
	}
	posters.Wait()
	h.session.own(t.Context()) // whoever had it has run what was posted
	h.session.release()
	if ran.Load() != 50 {
		t.Errorf("%d of 50 posted pieces of work ran", ran.Load())
	}
}

// TestClient_Files: the editor's file system is used only when it both
// reads and writes, and a file it does not have is a missing file.
func TestClient_Files(t *testing.T) {
	var files [2]interface {
		ReadText(context.Context, string) (string, error)
		WriteText(context.Context, string, string) error
	}
	for i, caps := range []string{`{"fs":{"readTextFile":true}}`, `{"fs":{"readTextFile":true,"writeTextFile":true}}`} {
		h := &host{t: t, agent: newAgent(t, llmtest.NewScripted(), kit.Toolset{})}
		e := connect(t, Config{Open: func(ctx context.Context, req OpenRequest) (*Session, error) {
			if f := req.Client.Files(); f != nil {
				files[i] = f
			}
			return h.open(ctx, req)
		}}, caps)
		e.open(t.TempDir())
		e.mu.Lock()
		e.files["/p/a.txt"] = "unsaved"
		e.mu.Unlock()
	}
	if files[0] != nil {
		t.Error("an editor that only reads was used for files")
	}
	f := files[1]
	if f == nil {
		t.Fatal("an editor that reads and writes was not used for files")
	}
	if text, err := f.ReadText(t.Context(), "/p/a.txt"); err != nil || text != "unsaved" {
		t.Errorf("ReadText = %q, %v", text, err)
	}
	if _, err := f.ReadText(t.Context(), "/p/none.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReadText of a file the editor lacks: %v; want it missing", err)
	}
	if err := f.WriteText(t.Context(), "/p/b.txt", "new"); err != nil {
		t.Errorf("WriteText: %v", err)
	}
}

// TestTools_Describe: kit's tools are shown by what they do, with the
// files they touch as absolute paths. An edit carries no diff: its
// arguments are not the file's text. A host's own diff is passed on.
func TestTools_Describe(t *testing.T) {
	dir := t.TempDir()
	d := Tools(dir)
	for _, tc := range []struct {
		name, args, title string
		kind              Kind
		path              string
		diffs             int
	}{
		{"read_file", `{"path":"a.go","offset":7}`, "Read a.go", KindRead, filepath.Join(dir, "a.go"), 0},
		{"edit_file", `{"path":"a.go","old_string":"x","new_string":"y"}`, "Edit a.go", KindEdit, filepath.Join(dir, "a.go"), 0},
		{"write_file", `{"path":"new.txt","content":"x"}`, "Write new.txt", KindEdit, filepath.Join(dir, "new.txt"), 0},
		{"apply_patch", `{"input":"*** Begin Patch\n*** Add File: p.txt\n+x\n*** End Patch"}`, "Patch p.txt", KindEdit, filepath.Join(dir, "p.txt"), 0},
		{"bash", `{"command":"go test ./..."}`, "go test ./...", KindExecute, "", 0},
		{"search_project", `{"pattern":"TODO"}`, "Search TODO", KindSearch, "", 0},
		{"glob", `{"pattern":"**/*.go"}`, "Find **/*.go", KindSearch, "", 0},
		{"mcp__x__y", `{"q":1}`, "mcp__x__y", KindOther, "", 0},
		{"read_file", `not json`, "read_file", KindOther, "", 0},
	} {
		got := d.call("id", tc.name, tc.args)
		path := ""
		if len(got.Locations) > 0 {
			path = got.Locations[0].Path
		}
		diffs := 0
		for _, c := range got.Content {
			if c.Type == "diff" {
				diffs++
			}
		}
		if got.Title != tc.title || got.Kind != tc.kind || path != tc.path || diffs != tc.diffs {
			t.Errorf("%s %s = title %q, kind %s, path %q, %d diffs; want %q, %s, %q, %d",
				tc.name, tc.args, got.Title, got.Kind, path, diffs, tc.title, tc.kind, tc.path, tc.diffs)
		}
	}
	old := "a\n"
	own := Describer(func(string, string) View { return View{Diffs: []Diff{{Path: "/p/f", Old: &old, New: "b\n"}}} })
	if got := own.call("id", "set", `{}`); len(got.Content) != 1 || got.Content[0].Type != "diff" || *got.Content[0].NewText != "b\n" {
		t.Errorf("a host's diff: %+v; want it as diff content", got.Content)
	}
	if got := Describer(nil).call("id", "anything", `{}`); got.Title != "anything" || got.Kind != KindOther {
		t.Errorf("no describer: %+v; want the tool's name", got)
	}
}

// TestServe_Plan: a to-do list the model sets is the editor's plan, not
// a tool call; one the tool refuses is shown as the failed call it is.
func TestServe_Plan(t *testing.T) {
	list := `{"todos":[{"content":"read","status":"completed"},{"content":"fix","status":"in_progress"}]}`
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(llmtest.Call("p1", todo.Name, list), llmtest.Call("p2", todo.Name, `{"todos":[{"content":"","status":"pending"}]}`)),
		llmtest.Text("working"),
	)
	h := &host{t: t, agent: newAgent(t, provider, kit.Toolset{Tools: []kit.Tool{todo.Tool()}}), opts: SessionOptions{Describe: Tools(t.TempDir())}}
	e := connect(t, Config{Open: h.open}, "{}")
	id := e.open(t.TempDir())
	if got := e.prompt(id, "go"); got != EndTurn {
		t.Fatalf("prompt = %s", got)
	}
	_, raw := e.snapshot()
	want := `"sessionUpdate":"plan","entries":[{"content":"read","priority":"medium","status":"completed"},{"content":"fix","priority":"medium","status":"in_progress"}]`
	if !strings.Contains(raw, want) || strings.Count(raw, `"sessionUpdate":"plan"`) != 1 {
		t.Errorf("want one plan update %s:\n%s", want, raw)
	}
	if strings.Contains(raw, `"toolCallId":"p1"`) || !strings.Contains(raw, `"toolCallId":"p2"`) {
		t.Errorf("want the list not shown as a call, and the refused one shown:\n%s", raw)
	}
}

// TestServe_PlanBlockedAndCleared: a to-do call a hook blocks is shown as
// the failed call it is; /clear takes the plan out of the editor.
func TestServe_PlanBlockedAndCleared(t *testing.T) {
	list := `{"todos":[{"content":"fix","status":"in_progress"}],"path":1}`
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(llmtest.Call("p1", todo.Name, list), llmtest.Call("p2", todo.Name, `{"todos":[{"content":"blocked","status":"pending"}]}`)),
		llmtest.Text("working"),
	)
	block := kit.Hooks{BeforeToolCall: func(_ context.Context, c kit.BeforeToolCallInput) (kit.BeforeToolCallResult, error) {
		return kit.BeforeToolCallResult{Block: strings.Contains(c.Args, "blocked"), Reason: "not now"}, nil
	}}
	h := &host{t: t, agent: newAgent(t, provider, kit.Toolset{Tools: []kit.Tool{todo.Tool()}, Hooks: block}),
		opts: SessionOptions{Describe: Tools(t.TempDir())},
		setup: func(s *Session) {
			reg := command.NewRegistry()
			if _, err := reg.RegisterAll(Commands(s)...); err != nil {
				t.Fatal(err)
			}
			s.SetCommands(reg)
		}}
	e := connect(t, Config{Open: h.open}, "{}")
	id := e.open(t.TempDir())
	if got := e.prompt(id, "go"); got != EndTurn {
		t.Fatalf("prompt = %s", got)
	}
	updates, raw := e.snapshot()
	// A field the list does not have still leaves it a plan.
	if !strings.Contains(raw, `"sessionUpdate":"plan","entries":[{"content":"fix"`) || strings.Contains(raw, `"toolCallId":"p1"`) {
		t.Errorf("want p1 as the plan, not a call:\n%s", raw)
	}
	if done, ok := find(updates, updateToolDone, "p2"); !ok || done.Status != statusFailed {
		t.Errorf("the blocked call = %+v, %v; want it shown, failed\n%s", done, ok, raw)
	}
	e.prompt(id, "/clear")
	if _, raw := e.snapshot(); !strings.Contains(raw, `"sessionUpdate":"plan","entries":[]`) {
		t.Errorf("after /clear the plan was not emptied:\n%s", raw)
	}
}

// TestServe_PlanApproved: a plan call the person was asked about, and
// allowed, ends completed as well as setting the plan.
func TestServe_PlanApproved(t *testing.T) {
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(llmtest.Call("p1", todo.Name, `{"todos":[{"content":"fix","status":"pending"}]}`)),
		llmtest.Text("working"),
	)
	gate := permission.New() // the tool has no policy: asked about
	gate.SetMode(permission.Approve)
	h := &host{t: t, agent: newAgent(t, provider, kit.Toolset{Tools: []kit.Tool{todo.Tool()}, Hooks: gate.Hooks()}),
		opts:  SessionOptions{Describe: Tools(t.TempDir())},
		setup: func(s *Session) { gate.SetAsker(s.Ask) }}
	e := connect(t, Config{Open: h.open}, "{}")
	id := e.open(t.TempDir())
	if got := e.prompt(id, "go"); got != EndTurn {
		t.Fatalf("prompt = %s", got)
	}
	updates, raw := e.snapshot()
	done, ok := find(updates, updateToolDone, "p1")
	if !strings.Contains(raw, `"sessionUpdate":"plan"`) || !ok || done.Status != statusCompleted {
		t.Errorf("the approved plan call = %+v, %v; want the plan sent and the call completed\n%s", done, ok, raw)
	}
}

// TestServe_Thoughts: the model's reasoning reaches the editor as thought
// chunks, apart from the answer.
func TestServe_Thoughts(t *testing.T) {
	provider := llmtest.NewScripted([]llm.StreamEvent{{Thinking: "weighing "}, {Thinking: "it"}, {Token: "answer"}, {Done: true}})
	h := &host{t: t, agent: newAgent(t, provider, kit.Toolset{})}
	e := connect(t, Config{Open: h.open}, "{}")
	id := e.open(t.TempDir())
	if got := e.prompt(id, "go"); got != EndTurn || e.said() != "answer" {
		t.Fatalf("prompt = %s, said %q; want the answer alone in the message", got, e.said())
	}
	if got := e.streamed(updateThought); got != "weighing it" {
		t.Errorf("thoughts = %q; want weighing it", got)
	}
}
