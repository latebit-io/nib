package parity

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// turn answers one model request.
type turn func(w http.ResponseWriter, r *http.Request)

// model is a scripted chat-completions endpoint on loopback.
type model struct {
	*httptest.Server
	t *testing.T

	// mu guards the fields below.
	mu       sync.Mutex
	turns    []turn
	requests []request
}

// request is one recorded call to the model.
type request struct {
	Path   string
	Header http.Header
	Body   struct {
		Model    string    `json:"model"`
		Stream   bool      `json:"stream"`
		Messages []message `json:"messages"`
		Tools    []toolDef `json:"tools"`
	}
}

// toolDef is one offered tool.
type toolDef struct {
	Function struct {
		Name       string `json:"name"`
		Parameters struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		} `json:"parameters"`
	} `json:"function"`
}

// message is one chat message on the wire.
type message struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCalls  []call `json:"tool_calls"`
	ToolCallID string `json:"tool_call_id"`
}

// call is one tool call on the wire.
type call struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// newModel serves turns in order; further requests fail the test.
func newModel(t *testing.T, turns ...turn) *model {
	t.Helper()
	m := &model{t: t, turns: turns}
	m.Server = httptest.NewServer(m)
	t.Cleanup(m.Close)
	return m
}

// newTLSModel serves turns over HTTPS with cert.
func newTLSModel(t *testing.T, cert tls.Certificate, turns ...turn) *model {
	t.Helper()
	m := &model{t: t, turns: turns}
	m.Server = httptest.NewUnstartedServer(m)
	m.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	// Drops the reports of refused handshakes.
	m.Config.ErrorLog = log.New(io.Discard, "", 0)
	m.StartTLS()
	t.Cleanup(m.Close)
	return m
}

// ServeHTTP records the request and plays the next turn.
func (m *model) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req := request{Path: r.URL.Path, Header: r.Header.Clone()}
	data, err := io.ReadAll(r.Body)
	if err == nil {
		err = json.Unmarshal(data, &req.Body)
	}
	if err != nil {
		m.t.Errorf("model request: %v\n%s", err, data)
	}
	m.mu.Lock()
	n := len(m.requests)
	m.requests = append(m.requests, req)
	m.mu.Unlock()
	if n >= len(m.turns) {
		m.t.Errorf("request %d; the script has %d turns", n+1, len(m.turns))
		http.Error(w, "script over", http.StatusTeapot)
		return
	}
	m.turns[n](w, r)
}

// seen returns the requests so far, failing unless want arrived.
func (m *model) seen(want int) []request {
	m.t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.requests) != want {
		m.t.Fatalf("model got %d requests; want %d", len(m.requests), want)
	}
	return m.requests
}

// result returns id's tool result in the last request.
func (m *model) result(want int, id string) string {
	m.t.Helper()
	reqs := m.seen(want)
	for _, msg := range reqs[want-1].Body.Messages {
		if msg.Role == "tool" && msg.ToolCallID == id {
			return msg.Content
		}
	}
	m.t.Fatalf("request %d has no result for %s", want, id)
	return ""
}

// done ends a stream normally.
const done = "data: [DONE]\n\n"

// delta is one stream event carrying part of an answer.
func delta(text string, calls ...call) string {
	d := map[string]any{}
	if text != "" {
		d["content"] = text
	}
	if len(calls) > 0 {
		d["tool_calls"] = calls
	}
	return event(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": d}}})
}

// event encodes v as one server-sent event.
func event(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err) // a test value that cannot be encoded
	}
	return "data: " + string(data) + "\n\n"
}

// raw streams parts, flushing after each.
func raw(parts ...string) turn {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, part := range parts {
			send(w, part)
		}
	}
}

// send writes part and flushes; a hung-up client ends it.
func send(w http.ResponseWriter, part string) {
	if _, err := io.WriteString(w, part); err != nil {
		return
	}
	w.(http.Flusher).Flush()
}

// say answers with text, one event per chunk.
func say(chunks ...string) turn {
	var parts []string
	for _, chunk := range chunks {
		parts = append(parts, delta(chunk))
	}
	return raw(append(parts, done)...)
}

// ask answers with text, then tool calls.
func ask(text string, calls ...call) turn {
	var parts []string
	if text != "" {
		parts = append(parts, delta(text))
	}
	for i, c := range calls {
		c.Index = i
		parts = append(parts, delta("", c))
	}
	return raw(append(parts, done)...)
}

// use is a tool call; string args go as is.
func use(id, name string, args any) call {
	c := call{ID: id, Type: "function"}
	c.Function.Name = name
	if text, ok := args.(string); ok {
		c.Function.Arguments = text
		return c
	}
	data, err := json.Marshal(args)
	if err != nil {
		panic(err) // a test value that cannot be encoded
	}
	c.Function.Arguments = string(data)
	return c
}

// bash is a call that runs command in the shell.
func bash(id, command string) call { return use(id, "bash", map[string]any{"command": command}) }

// refuse answers with an HTTP status and body.
func refuse(status int, body string) turn {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body) // drops the error of a hung-up client
	}
}

// cut streams parts, then drops the connection.
func cut(parts ...string) turn {
	return func(w http.ResponseWriter, r *http.Request) {
		raw(parts...)(w, r)
		panic(http.ErrAbortHandler)
	}
}

// hang streams text, closes started, then waits for a hang-up.
func hang(text string, started chan<- struct{}) turn {
	return func(w http.ResponseWriter, r *http.Request) {
		raw(delta(text))(w, r)
		close(started)
		<-r.Context().Done()
	}
}
