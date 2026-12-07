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

// ErrAuthRequired marks a [Config.Open] error needing a sign-in first.
var ErrAuthRequired = errors.New("sign-in required")

// Config is what a host gives [Serve].
type Config struct {
	// Info names the agent to the editor.
	Info Implementation
	// AuthMethods are the ways to sign in.
	AuthMethods []AuthMethod
	// Open opens a session for the editor. Required.
	Open func(ctx context.Context, req OpenRequest) (*Session, error)
}

// OpenRequest is the editor's request for a session.
type OpenRequest struct {
	// Dir is the session's working directory, absolute.
	Dir string
	// Servers are the editor's MCP servers for the session.
	Servers []MCPServer
	// Client is the editor's side of the session, for [SessionOptions].
	Client *Client
	// SignIn reports that the editor can run a sign-in method.
	SignIn bool
}

// Serve speaks the protocol on in and out.
func Serve(ctx context.Context, in io.ReadCloser, out io.WriteCloser, cfg Config) error {
	if cfg.Open == nil {
		return errors.New("acp: Config.Open is required")
	}
	// Updates wait for room; prompt lines carry base64 images.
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

// invalid is the error for unusable request parameters.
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
	// The answer names the one version spoken.
	res := initializeResult{ProtocolVersion: ProtocolVersion, AgentInfo: s.cfg.Info, AuthMethods: []AuthMethod{}}
	res.AgentCapabilities.PromptCapabilities.EmbeddedContext = true
	res.AgentCapabilities.PromptCapabilities.Image = true
	res.AgentCapabilities.MCPCapabilities.HTTP = true
	res.AuthMethods = append(res.AuthMethods, s.signIns(p.ClientCapabilities)...)
	return res, nil
}

// signIns returns the sign-in methods an editor can run.
func (s *server) signIns(caps ClientCapabilities) []AuthMethod {
	var methods []AuthMethod
	for _, m := range s.cfg.AuthMethods {
		if m.Type != AuthTerminal || caps.Auth.Terminal {
			methods = append(methods, m)
		}
	}
	return methods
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
	sess, err := s.cfg.Open(ctx, OpenRequest{
		Dir: filepath.Clean(p.Cwd), Servers: p.MCPServers, Client: client, SignIn: len(s.signIns(caps)) > 0,
	})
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
	// goLive runs after the answer carrying the session's id.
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

// cancel signals a session's prompt to stop.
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

func (s *server) setConfig(ctx context.Context, raw json.RawMessage) (any, error) {
	var p setConfigParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	sess, err := s.session(p.SessionID)
	if err != nil {
		return nil, err
	}
	var value string
	if json.Unmarshal(p.Value, &value) != nil {
		return nil, invalid("no option %q takes the value %s", p.ConfigID, p.Value)
	}
	if p.ConfigID == modeConfig {
		err = sess.chooseMode(value)
	} else {
		err = sess.chooseOption(ctx, p.ConfigID, value)
	}
	if err != nil {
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

// Client is the editor's side of one session.
type Client struct {
	conn      *jsonrpc.Conn
	sessionID string
	caps      ClientCapabilities
}

// Files returns the editor's read-write file system, or nil.
func (c *Client) Files() editor.Files {
	if c == nil || !c.caps.FS.ReadTextFile || !c.caps.FS.WriteTextFile {
		return nil
	}
	return clientFiles{c}
}

// update sends a session/update; a failure is only logged.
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
