package acp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"sync"

	"github.com/latebit-io/nib/kit/editor"
	"github.com/latebit-io/nib/kit/internal/jsonrpc"
	"github.com/latebit-io/nib/kit/internal/picture"
)

// ErrAuthRequired is in the chain of an [Config.Open] error when the
// person must sign in first: the editor is told so, and may offer the
// sign-in methods.
var ErrAuthRequired = errors.New("sign-in required")

// Config is what a host gives [Serve].
type Config struct {
	// Info names the agent to the editor.
	Info Implementation
	// AuthMethods are the ways to sign in. A terminal method is offered
	// only to an editor that can run it.
	AuthMethods []AuthMethod
	// Open opens a session for the editor. Required.
	Open func(ctx context.Context, req OpenRequest) (*Session, error)
}

// OpenRequest is the editor's request for a session.
type OpenRequest struct {
	// Dir is the session's working directory, absolute.
	Dir string
	// Servers are the MCP servers the editor asks the session to use.
	Servers []MCPServer
	// Client is the editor's side of the session, for [SessionOptions].
	Client *Client
}

// Serve speaks the protocol on in and out until the editor hangs up or
// ctx ends, then closes every session still open. Nothing else may
// write to out.
func Serve(ctx context.Context, in io.ReadCloser, out io.WriteCloser, cfg Config) error {
	if cfg.Open == nil {
		return errors.New("acp: Config.Open is required")
	}
	// Updates wait for room: a dropped chunk would be a hole in the answer.
	// A prompt carries its images in its one line, base64-encoded.
	conn := jsonrpc.New(in, out, jsonrpc.Options{Name: "acp", Framing: jsonrpc.Lines, Block: true, MaxMessageSize: picture.MaxTotalBytes*4/3 + jsonrpc.MaxMessageSize})
	s := &server{cfg: cfg, conn: conn, sessions: map[string]*Session{}}
	conn.OnRequest("initialize", s.initialize)
	conn.OnRequest("session/new", s.newSession)
	conn.OnRequest("session/prompt", s.prompt)
	conn.OnRequest("session/set_mode", s.setMode)
	conn.OnRequest("session/set_config_option", s.setConfig)
	conn.OnRequest("session/close", s.closeSession)
	conn.OnNotification("session/cancel", s.cancel)
	conn.Start()
	select {
	case <-ctx.Done():
	case <-conn.Done():
	}
	conn.Close()
	s.mu.Lock()
	open := s.sessions
	s.sessions = nil
	s.mu.Unlock()
	for _, sess := range open {
		sess.Close()
	}
	return nil
}

// server is one connection's state.
type server struct {
	cfg  Config
	conn *jsonrpc.Conn

	mu       sync.Mutex
	ready    bool // initialize was answered
	caps     ClientCapabilities
	sessions map[string]*Session // nil once the connection has ended
}

// invalid is the error for a request whose parameters cannot be used.
func invalid(format string, args ...any) error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf(format, args...)}
}

// decode reads a request's parameters into p.
func decode(raw json.RawMessage, p any) error {
	if err := json.Unmarshal(raw, p); err != nil {
		return invalid("%v", err)
	}
	return nil
}

func (s *server) initialize(_ context.Context, raw json.RawMessage) (any, error) {
	var p initializeParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.ready, s.caps = true, p.ClientCapabilities
	s.mu.Unlock()
	// One version is spoken: an editor that needs another hangs up.
	res := initializeResult{ProtocolVersion: ProtocolVersion, AgentInfo: s.cfg.Info, AuthMethods: []AuthMethod{}}
	res.AgentCapabilities.PromptCapabilities.EmbeddedContext = true
	res.AgentCapabilities.PromptCapabilities.Image = true
	res.AgentCapabilities.MCPCapabilities.HTTP = true
	for _, m := range s.cfg.AuthMethods {
		if m.Type != AuthTerminal || p.ClientCapabilities.Auth.Terminal {
			res.AuthMethods = append(res.AuthMethods, m)
		}
	}
	return res, nil
}

func (s *server) newSession(ctx context.Context, raw json.RawMessage) (any, error) {
	var p newSessionParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	s.mu.Lock()
	ready, caps := s.ready, s.caps
	s.mu.Unlock()
	if !ready {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: "initialize comes first"}
	}
	if !filepath.IsAbs(p.Cwd) {
		return nil, invalid("cwd %q is not an absolute path", p.Cwd)
	}
	client := &Client{conn: s.conn, sessionID: "sess_" + rand.Text(), caps: caps}
	sess, err := s.cfg.Open(ctx, OpenRequest{Dir: filepath.Clean(p.Cwd), Servers: p.MCPServers, Client: client})
	if errors.Is(err, ErrAuthRequired) {
		return nil, &jsonrpc.Error{Code: CodeAuthRequired, Message: err.Error()}
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	ended := s.sessions == nil
	if !ended {
		s.sessions[client.sessionID] = sess
	}
	s.mu.Unlock()
	if ended {
		sess.Close()
		return nil, jsonrpc.ErrClosed
	}
	res := newSessionResult{SessionID: client.sessionID, Modes: sess.modeState(), ConfigOptions: sess.configOptions()}
	// The editor learns the session's id from the answer: its commands
	// can only follow.
	return jsonrpc.After{Result: res, Then: func() { sess.Post(sess.goLive) }}, nil
}

// session finds an open session by id.
func (s *server) session(id string) (*Session, error) {
	s.mu.Lock()
	sess := s.sessions[id]
	s.mu.Unlock()
	if sess == nil {
		data, err := json.Marshal(sessionParams{SessionID: id})
		if err != nil {
			return nil, err
		}
		return nil, &jsonrpc.Error{Code: CodeNotFound, Message: "no such session", Data: data}
	}
	return sess, nil
}

func (s *server) prompt(ctx context.Context, raw json.RawMessage) (any, error) {
	var p promptParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	sess, err := s.session(p.SessionID)
	if err != nil {
		return nil, err
	}
	reason, err := sess.prompt(ctx, p.Prompt)
	if err != nil {
		return nil, err
	}
	return promptResult{StopReason: reason}, nil
}

// cancel stops a session's prompt. It runs on the reader, so it only
// signals: the prompt's own answer says it was cancelled.
func (s *server) cancel(raw json.RawMessage) {
	var p sessionParams
	if err := json.Unmarshal(raw, &p); err != nil {
		slog.Debug("acp: session/cancel", "err", err)
		return
	}
	if sess, err := s.session(p.SessionID); err == nil {
		sess.Cancel()
	}
}

func (s *server) setMode(_ context.Context, raw json.RawMessage) (any, error) {
	var p setModeParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	sess, err := s.session(p.SessionID)
	if err != nil {
		return nil, err
	}
	return struct{}{}, sess.chooseMode(p.ModeID)
}

func (s *server) setConfig(_ context.Context, raw json.RawMessage) (any, error) {
	var p setConfigParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	sess, err := s.session(p.SessionID)
	if err != nil {
		return nil, err
	}
	var mode string
	if p.ConfigID != modeConfig || json.Unmarshal(p.Value, &mode) != nil {
		return nil, invalid("no option %q takes the value %s", p.ConfigID, p.Value)
	}
	if err := sess.chooseMode(mode); err != nil {
		return nil, err
	}
	return setConfigResult{ConfigOptions: sess.configOptions()}, nil
}

// closeSession ends a session. One already gone is no error.
func (s *server) closeSession(_ context.Context, raw json.RawMessage) (any, error) {
	var p sessionParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	s.mu.Lock()
	sess := s.sessions[p.SessionID]
	delete(s.sessions, p.SessionID)
	s.mu.Unlock()
	if sess != nil {
		sess.Close()
	}
	return struct{}{}, nil
}

// Client is the editor's side of one session: where its updates and
// questions go, and what the editor offers.
type Client struct {
	conn      *jsonrpc.Conn
	sessionID string
	caps      ClientCapabilities
}

// Files returns the editor's file system, or nil unless it both reads
// and writes: with one alone, the editor and the disk would drift apart.
func (c *Client) Files() editor.Files {
	if !c.caps.FS.ReadTextFile || !c.caps.FS.WriteTextFile {
		return nil
	}
	return clientFiles{c}
}

// update sends a session/update. The editor having gone is not an
// error worth more than a log line: the connection's end stops the run.
func (c *Client) update(u any) {
	if err := c.conn.Notify("session/update", updateParams{SessionID: c.sessionID, Update: u}); err != nil {
		slog.Debug("acp: session/update", "err", err)
	}
}

// clientFiles is [editor.Files] over the editor's fs methods.
type clientFiles struct{ c *Client }

// ReadText implements [editor.Files].
func (f clientFiles) ReadText(ctx context.Context, path string) (string, error) {
	raw, err := f.c.conn.Call(ctx, "fs/read_text_file", readFileParams{SessionID: f.c.sessionID, Path: path})
	if e, ok := errors.AsType[*jsonrpc.Error](err); ok && e.Code == CodeNotFound {
		return "", fmt.Errorf("the editor has no such file: %w", fs.ErrNotExist)
	}
	if err != nil {
		return "", fmt.Errorf("the editor could not read it: %w", err)
	}
	var res readFileResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("the editor's answer: %w", err)
	}
	return res.Content, nil
}

// WriteText implements [editor.Files].
func (f clientFiles) WriteText(ctx context.Context, path, text string) error {
	if _, err := f.c.conn.Call(ctx, "fs/write_text_file", writeFileParams{SessionID: f.c.sessionID, Path: path, Content: text}); err != nil {
		return fmt.Errorf("the editor could not write %s: %w", path, err)
	}
	return nil
}
