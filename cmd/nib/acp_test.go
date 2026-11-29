package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/ai/llmtest"
	"github.com/latebit-io/nib/kit/acp"
	"github.com/latebit-io/nib/kit/memory"
	"github.com/latebit-io/nib/kit/permission"
)

// wire is any JSON-RPC message, as the test's editor reads it.
type wire struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// acpEditor is a small editor on the other end of `nib acp`: it keeps
// the updates, writes files into a map, and allows what it is asked.
type acpEditor struct {
	t  *testing.T
	to io.Writer

	mu       sync.Mutex
	next     int
	waiting  map[string]chan wire
	updates  []string
	buffers  map[string]string // what the editor has open, saved or not
	written  map[string]string
	asked    int
	question string // the latest permission request
}

// say writes one message.
func (e *acpEditor) say(m map[string]any) {
	m["jsonrpc"] = "2.0"
	line, err := json.Marshal(m)
	if err != nil {
		e.t.Error(err)
		return
	}
	if _, err := e.to.Write(append(line, '\n')); err != nil {
		e.t.Logf("the editor's write: %v", err)
	}
}

// read routes what nib sends until its output ends.
func (e *acpEditor) read(from io.Reader) {
	lines := bufio.NewScanner(from)
	lines.Buffer(make([]byte, 64<<10), 4<<20)
	for lines.Scan() {
		var m wire
		if err := json.Unmarshal(lines.Bytes(), &m); err != nil {
			e.t.Errorf("nib wrote a line that is not JSON: %q", lines.Text())
			continue
		}
		switch {
		case m.Method == "session/update":
			e.mu.Lock()
			e.updates = append(e.updates, string(m.Params))
			e.mu.Unlock()
		case m.Method == "fs/read_text_file":
			var p struct{ Path string }
			if err := json.Unmarshal(m.Params, &p); err != nil {
				e.t.Error(err)
			}
			e.mu.Lock()
			text := e.buffers[p.Path]
			e.mu.Unlock()
			go e.say(map[string]any{"id": m.ID, "result": map[string]string{"content": text}})
		case m.Method == "fs/write_text_file":
			var p struct{ Path, Content string }
			if err := json.Unmarshal(m.Params, &p); err != nil {
				e.t.Error(err)
			}
			e.mu.Lock()
			e.written[p.Path] = p.Content
			e.mu.Unlock()
			go e.say(map[string]any{"id": m.ID, "result": struct{}{}})
		case m.Method == "session/request_permission":
			e.mu.Lock()
			e.asked++
			e.question = string(m.Params)
			e.mu.Unlock()
			go e.say(map[string]any{"id": m.ID, "result": map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": "allow"}}})
		case m.Method != "":
			go e.say(map[string]any{"id": m.ID, "error": map[string]any{"code": -32601, "message": "not supported"}})
		default:
			e.mu.Lock()
			ch := e.waiting[string(m.ID)]
			delete(e.waiting, string(m.ID))
			e.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		}
	}
}

// call sends a request and returns the answer.
func (e *acpEditor) call(method string, params any) wire {
	e.t.Helper()
	e.mu.Lock()
	e.next++
	id := strconv.Itoa(e.next)
	ch := make(chan wire, 1)
	e.waiting[id] = ch
	e.mu.Unlock()
	e.say(map[string]any{"id": e.next, "method": method, "params": params})
	select {
	case m := <-ch:
		return m
	case <-time.After(10 * time.Second):
		e.t.Fatalf("no answer to %s", method)
		return wire{}
	}
}

// prompt sends text to the session and returns the stop reason.
func (e *acpEditor) prompt(session, text string) string {
	e.t.Helper()
	m := e.call("session/prompt", map[string]any{"sessionId": session, "prompt": []map[string]string{{"type": "text", "text": text}}})
	if m.Error != nil {
		e.t.Fatalf("prompt %q: %s", text, m.Error.Message)
	}
	var res struct{ StopReason string }
	if err := json.Unmarshal(m.Result, &res); err != nil {
		e.t.Fatal(err)
	}
	return res.StopReason
}

// seen is every update so far, one per line.
func (e *acpEditor) seen() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.updates, "\n")
}

// TestACP_Session: an edit reads and writes the editor's buffer; a
// question shows every place it changes; the mode follows /approve and
// the editor's choice alike; nib's own commands answer in the conversation.
func TestACP_Session(t *testing.T) {
	isolate(t)
	root := t.TempDir()
	target, twice := filepath.Join(root, "a.txt"), filepath.Join(root, "c.txt")
	for path, text := range map[string]string{target: "old\n", twice: "x\nkeep\nx\n"} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(llmtest.Call("c1", "edit_file", `{"path":"a.txt","old_string":"draft","new_string":"final"}`)), llmtest.Text("written"),
		llmtest.ToolCalls(llmtest.Call("c2", "edit_file", `{"path":"c.txt","old_string":"x","new_string":"y","replace_all":true}`)), llmtest.Text("asked first"),
	)
	var s *session
	closed := make(chan struct{})
	cfg := acp.Config{Open: func(ctx context.Context, req acp.OpenRequest) (*acp.Session, error) {
		servers, skipped := editorServers(req.Servers)
		var err error
		s, err = newSession(ctx, req.Dir, "base", nil, &llmconfig.Resolved{}, provider, choices{editor: req.Client.Files(), servers: servers})
		if err != nil {
			return nil, err
		}
		return hostSession(req.Client, s, false, skipped, func() { close(closed) })
	}}
	fromEditor, toNib := io.Pipe()
	fromNib, toEditor := io.Pipe()
	served := make(chan error, 1)
	go func() { served <- acp.Serve(context.Background(), fromEditor, toEditor, cfg) }()
	e := &acpEditor{t: t, to: toNib, waiting: map[string]chan wire{}, written: map[string]string{}, buffers: map[string]string{target: "draft\n", twice: "x\nkeep\nx\n"}}
	go e.read(fromNib)

	e.call("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{"fs": map[string]bool{"readTextFile": true, "writeTextFile": true}}})
	opened := e.call("session/new", map[string]any{"cwd": root, "mcpServers": []map[string]any{{"type": "sse", "name": "old", "url": "http://127.0.0.1:1/sse"}}})
	var res struct {
		SessionID string
		Modes     struct{ CurrentModeID string }
	}
	if err := json.Unmarshal(opened.Result, &res); err != nil || opened.Error != nil || res.Modes.CurrentModeID != modeID(permission.Autonomous) {
		t.Fatalf("session/new = %s, %+v, %v; want a session in the autonomous mode", opened.Result, opened.Error, err)
	}
	id := res.SessionID

	if got := e.prompt(id, "write it"); got != "end_turn" {
		t.Errorf("stop reason = %s", got)
	}
	e.mu.Lock()
	written := e.written[target]
	e.mu.Unlock()
	if disk, err := os.ReadFile(target); err != nil || string(disk) != "old\n" || written != "final\n" {
		t.Errorf("the editor got %q, the disk has %q (%v); want the unsaved text edited, through the editor", written, disk, err)
	}
	seen := e.seen()
	for _, want := range []string{`"kind":"edit"`, `"title":"Edit a.txt"`, `"status":"completed"`, "Replaced 1 occurrence", "only programs and HTTP endpoints are supported", "written"} {
		if !strings.Contains(seen, want) {
			t.Errorf("the editor never saw %s in:\n%s", want, seen)
		}
	}

	e.prompt(id, "/approve on")
	if seen := e.seen(); !strings.Contains(seen, `"currentModeId":"approve"`) || s.assembly.Permission.Mode() != permission.Approve {
		t.Errorf("after /approve on the editor saw:\n%s", seen)
	}
	e.prompt(id, "write another")
	e.mu.Lock()
	asked, question, wrote := e.asked, e.question, e.written[twice]
	e.mu.Unlock()
	if asked != 1 || wrote != "y\nkeep\ny\n" || strings.Count(question, "+y") != 2 || strings.Contains(question, `"type":"diff"`) {
		t.Errorf("in approve mode: asked %d times, wrote %q; want one question showing both places, then the write:\n%s", asked, wrote, question)
	}
	if m := e.call("session/set_mode", map[string]string{"sessionId": id, "modeId": modeID(permission.Autonomous)}); m.Error != nil || s.assembly.Permission.Mode() != permission.Autonomous {
		t.Errorf("set_mode: %+v, gate in mode %v; want autonomous", m.Error, s.assembly.Permission.Mode())
	}
	e.prompt(id, "/extension")
	if seen := e.seen(); !strings.Contains(seen, "workspace") || !strings.Contains(seen, `"name":"extension"`) || !strings.Contains(seen, `"name":"clear"`) {
		t.Errorf("the commands and /extension's answer are missing from:\n%s", seen)
	}

	if err := toNib.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("nib did not stop when the editor hung up")
	}
	select {
	case <-closed:
	default:
		t.Error("the session was not closed when the editor hung up")
	}
}

// TestACP_Setup: `nib acp` refuses stray arguments; a project with no
// credentials asks the editor for a sign-in, which is offered for each
// profile that takes one; the editor's servers become the person's own.
func TestACP_Setup(t *testing.T) {
	isolate(t)
	for _, env := range []string{"LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL", "ANTHROPIC_API_KEY", "OPENAI_API_KEY"} {
		t.Setenv(env, "")
	}
	if err := runACP([]string{"extra"}); err == nil || !strings.Contains(err.Error(), "usage: nib acp") {
		t.Errorf("nib acp extra: %v; want the usage", err)
	}
	if _, err := openACP(t.Context(), acp.OpenRequest{Dir: t.TempDir()}, choices{}, nil); !errors.Is(err, acp.ErrAuthRequired) || !strings.Contains(err.Error(), "no LLM credentials") {
		t.Errorf("a session without credentials: %v; want a sign-in asked for", err)
	}
	// A project's own sign-in profile: the answer names the project,
	// since the editor's sign-in was offered for another directory.
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	profile := `{"active":"work","profiles":{"work":{"oauth_provider":"openai","model":"m"}}}`
	if err := os.WriteFile(filepath.Join(project, ".project", "llm.json"), []byte(profile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openACP(t.Context(), acp.OpenRequest{Dir: project}, choices{}, nil); !errors.Is(err, acp.ErrAuthRequired) || !strings.Contains(err.Error(), "run nib login --root "+project+" work") {
		t.Errorf("a project profile without a sign-in: %v; want the sign-in for that project named", err)
	}

	// One project under two spellings shares one store.
	opens, closes, opened := 0, 0, ""
	mem := &stores{dial: func(_ context.Context, root string) (memory.Store, func() error, error) {
		opens, opened = opens+1, root
		return nil, func() error { closes++; return nil }, nil
	}}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(project, link); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	_, first, err1 := mem.acquire(t.Context(), link)
	_, second, err2 := mem.acquire(t.Context(), project)
	if err1 != nil || err2 != nil || opens != 1 || opened != real {
		t.Fatalf("a link and its project: %d opens of %q (%v, %v); want one store, opened at %s", opens, opened, err1, err2, real)
	}
	first()
	first() // releasing twice gives it back once
	if closes != 0 {
		t.Error("the store was closed while a session still held it")
	}
	if second(); closes != 1 || len(mem.open) != 0 {
		t.Errorf("after the last release: %d closes, %d stores open; want it closed", closes, len(mem.open))
	}

	methods := signInMethods([]string{"chatgpt"})
	if len(methods) != 1 || methods[0].Type != acp.AuthTerminal || strings.Join(methods[0].Args, " ") != "login chatgpt" {
		t.Errorf("sign-in methods = %+v; want nib acp login chatgpt", methods)
	}
	servers, skipped := editorServers([]acp.MCPServer{
		{Name: "files", Command: "/bin/mcp", Args: []string{"--stdio"}, Env: []acp.NameValue{{Name: "K", Value: "v"}}},
		{Type: "http", Name: "api", URL: "https://example.test/mcp", Headers: []acp.NameValue{{Name: "Authorization", Value: "Bearer x"}}},
		{Type: "sse", Name: "old", URL: "https://example.test/sse"},
	})
	if len(servers) != 2 || servers[0].Command != "/bin/mcp" || servers[0].Env["K"] != "v" ||
		servers[1].URL != "https://example.test/mcp" || servers[1].Headers["Authorization"] != "Bearer x" || len(skipped) != 1 {
		t.Errorf("servers = %+v, skipped = %v; want the program and the endpoint, the SSE one skipped", servers, skipped)
	}
}
