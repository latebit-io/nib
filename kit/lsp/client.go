package lsp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/latebit-io/nib/kit/internal/termsafe"
	"github.com/latebit-io/nib/kit/proc"
)

const (
	// startTimeout bounds a server's start and handshake; some index first.
	startTimeout = 60 * time.Second
	// stopTimeout bounds a server's orderly shutdown before it is killed.
	stopTimeout = 2 * time.Second
	// maxResults bounds the locations or symbols one answer returns.
	maxResults = 200
)

// Position is a place in a document: a 0-based line, and a 0-based
// column counted in runes.
type Position struct {
	Line, Column int
}

// Location is a Position in a file. Its column is exact for a file the
// client has synced, and in the server's own units otherwise.
type Location struct {
	Path string
	Position
}

// Symbol is a named thing in a document or the workspace. Depth is its
// nesting in a document's outline.
type Symbol struct {
	Name, Kind, Container string
	Location
	Depth int
}

// Diagnostic is a problem a server reports in a file.
type Diagnostic struct {
	Position
	// Severity is error, warning, info or hint.
	Severity, Message, Source string
}

// severities names the protocol's DiagnosticSeverity values.
var severities = [...]string{"", "error", "warning", "info", "hint"}

// severityName returns a DiagnosticSeverity's name; a missing one, the
// protocol leaves to the client, is an error.
func severityName(sev int) string {
	if sev > 0 && sev < len(severities) {
		return severities[sev]
	}
	return "error"
}

// Client serves one project's files from the servers that can. Its
// methods are safe to call at once; Close ends every server.
type Client struct {
	root    string
	servers []Server

	mu      sync.Mutex
	running map[string]*session // by language; a failed start stays, with its error
	closed  bool
}

// maxOpen is how many files a server keeps open: each one costs it work
// at every change, so the least recently used are closed.
const maxOpen = 20

// session is one server, once ready is closed: running, or err.
type session struct {
	ready  chan struct{}
	err    error
	conf   Server
	cmd    *exec.Cmd
	conn   *conn
	enc    encoding
	stderr *proc.HeadTailWriter

	mu    sync.Mutex
	docs  map[string]*document // by URI
	used  []string             // open URIs, least recently used first
	diags map[string][]diagnostic
	pub   chan struct{} // closed and replaced at each publish
}

// document is a file as the server was last told it.
type document struct {
	version int
	text    string
	fresh   bool // a publish came for this version
}

// New returns a client for the project at root, using the first of
// servers that serves a file's extension. No server starts until used.
func New(root string, servers []Server) *Client {
	return &Client{root: root, servers: servers, running: map[string]*session{}}
}

// Serves reports whether a server is configured for path.
func (c *Client) Serves(path string) bool {
	_, ok := serverFor(c.servers, path)
	return ok
}

// session returns the server for path's language, started on first use.
func (c *Client) session(path string) (*session, error) {
	conf, ok := serverFor(c.servers, path)
	if !ok {
		return nil, fmt.Errorf("lsp: no language server for %s files", cmp.Or(filepath.Ext(path), filepath.Base(path)))
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errClosed
	}
	s, started := c.running[conf.Language]
	if !started {
		s = &session{ready: make(chan struct{}), conf: conf}
		c.running[conf.Language] = s
	}
	c.mu.Unlock()
	if !started {
		// One start per language: whoever came first starts it, the rest wait.
		s.err = s.start(c.root)
		close(s.ready)
	}
	<-s.ready
	return s, s.err
}

// start runs the server and completes the handshake.
func (s *session) start(root string) (err error) {
	s.docs, s.diags, s.pub = map[string]*document{}, map[string][]diagnostic{}, make(chan struct{})
	s.stderr = proc.NewHeadTailWriter(0, 0)
	s.cmd = exec.Command(s.conf.Command, s.conf.Args...)
	s.cmd.Dir, s.cmd.Stderr = root, s.stderr
	proc.Group(s.cmd) // what it starts in turn ends with it
	stdin, err := s.cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("lsp: %s: %w", s.conf.Command, err)
	}
	stdout, err := s.cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("lsp: %s: %w", s.conf.Command, err)
	}
	if err := s.cmd.Start(); err != nil {
		return fmt.Errorf("lsp: start %s: %w", s.conf.Command, err)
	}
	s.conn = newConn(stdout, stdin)
	defer func() {
		if err != nil {
			s.stop()
		}
	}()
	s.conn.onNotification("textDocument/publishDiagnostics", s.published)
	s.answer(root)
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	raw, err := s.conn.call(ctx, "initialize", initializeParams(root))
	if err != nil {
		tail := termsafe.Line(s.stderr.String(), maxStderr)
		return fmt.Errorf("lsp: %s did not start: %w: %s", s.conf.Command, err, cmp.Or(tail, "no output"))
	}
	var result struct {
		Capabilities struct {
			PositionEncoding encoding `json:"positionEncoding"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return fmt.Errorf("lsp: %s: initialize: %w", s.conf.Command, err)
	}
	s.enc = utf16Units
	if e := result.Capabilities.PositionEncoding; e == utf32Units || e == utf8Units {
		s.enc = e
	}
	if err := s.conn.notifyServer("initialized", struct{}{}); err != nil {
		return fmt.Errorf("lsp: %s: %w", s.conf.Command, err)
	}
	slog.Debug("lsp: started", "server", s.conf.Command, "encoding", s.enc)
	return nil
}

// maxStderr bounds the server output a start error carries.
const maxStderr = 500

// folders is the workspace a server is told about: the root alone.
func folders(root string) []map[string]string {
	return []map[string]string{{"uri": fileURI(root), "name": filepath.Base(root)}}
}

// answer sets the replies to what servers ask a client. Without one a
// server may wait, or stop using a feature.
func (s *session) answer(root string) {
	nothing := func(json.RawMessage) (any, error) { return nil, nil }
	s.conn.onRequest("client/registerCapability", nothing)
	s.conn.onRequest("client/unregisterCapability", nothing)
	s.conn.onRequest("window/workDoneProgress/create", nothing)
	s.conn.onRequest("workspace/configuration", func(raw json.RawMessage) (any, error) {
		var p struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return make([]any, len(p.Items)), nil // no settings: each server's defaults
	})
	s.conn.onRequest("workspace/workspaceFolders", func(json.RawMessage) (any, error) { return folders(root), nil })
}

// initializeParams is what the client tells a server about itself.
func initializeParams(root string) map[string]any {
	return map[string]any{
		"processId":        os.Getpid(),
		"clientInfo":       map[string]string{"name": "nib"},
		"rootUri":          fileURI(root),
		"workspaceFolders": folders(root),
		"capabilities": map[string]any{
			"general":   map[string]any{"positionEncodings": []encoding{utf32Units, utf16Units}},
			"workspace": map[string]any{"configuration": true, "workspaceFolders": true, "symbol": map[string]any{}},
			"textDocument": map[string]any{
				"synchronization":    map[string]any{},
				"hover":              map[string]any{"contentFormat": []string{"plaintext", "markdown"}},
				"definition":         map[string]any{"linkSupport": true},
				"references":         map[string]any{},
				"documentSymbol":     map[string]any{"hierarchicalDocumentSymbolSupport": true},
				"publishDiagnostics": map[string]any{"versionSupport": true},
			},
		},
	}
}

// published keeps a file's diagnostics and wakes whoever waits for them.
func (s *session) published(raw json.RawMessage) {
	var p publishParams
	if err := json.Unmarshal(raw, &p); err != nil {
		slog.Debug("lsp: diagnostics that do not parse", "err", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.diags[p.URI] = p.Diagnostics
	if d := s.docs[p.URI]; d != nil && (p.Version == nil || *p.Version >= d.version) {
		d.fresh = true
	}
	close(s.pub)
	s.pub = make(chan struct{})
}

// Sync tells path's server its text, starting the server if needed: a
// change made known before its diagnostics are waited for lets servers
// check several files together.
func (c *Client) Sync(path, text string) error {
	_, err := c.open(path, text)
	return err
}

// open tells path's server its text: opened the first time, changed when
// it differs from what the server has. The least recently used file past
// maxOpen is closed.
func (c *Client) open(path, text string) (*session, error) {
	s, err := c.session(path)
	if err != nil {
		return nil, err
	}
	uri := fileURI(path)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used = append(slices.DeleteFunc(s.used, func(u string) bool { return u == uri }), uri)
	switch d := s.docs[uri]; {
	case d == nil:
		s.docs[uri] = &document{version: 1, text: text}
		err = s.conn.notifyServer("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{"uri": uri, "languageId": languageID(s.conf, path), "version": 1, "text": text},
		})
	case d.text != text:
		d.version, d.text, d.fresh = d.version+1, text, false
		err = s.conn.notifyServer("textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": d.version},
			"contentChanges": []map[string]string{{"text": text}},
		})
	}
	for len(s.used) > maxOpen && err == nil {
		old := s.used[0]
		s.used = s.used[1:]
		delete(s.docs, old)
		delete(s.diags, old)
		err = s.conn.notifyServer("textDocument/didClose", map[string]any{"textDocument": documentID{URI: old}})
	}
	return s, err
}

// at is the request position for a place in text.
func (s *session) at(path, text string, p Position) positionParams {
	return positionParams{
		TextDocument: documentID{URI: fileURI(path)},
		Position:     position{Line: p.Line, Character: s.enc.units(line(text, p.Line), p.Column)},
	}
}

// line returns line n of text, or "".
func line(text string, n int) string {
	for l := range strings.Lines(text) {
		if n == 0 {
			return strings.TrimRight(l, "\r\n")
		}
		n--
	}
	return ""
}

// request syncs path's text, then sends method with the params built for
// its server.
func (c *Client) request(ctx context.Context, path, text, method string, params func(*session) any) (*session, json.RawMessage, error) {
	s, err := c.open(path, text)
	if err != nil {
		return nil, nil, err
	}
	raw, err := s.conn.call(ctx, method, params(s))
	return s, raw, err
}

// Definition returns where the symbol at p in path is defined.
func (c *Client) Definition(ctx context.Context, path, text string, p Position) ([]Location, error) {
	s, raw, err := c.request(ctx, path, text, "textDocument/definition", func(s *session) any { return s.at(path, text, p) })
	if err != nil {
		return nil, err
	}
	return s.locations(raw)
}

// References returns where the symbol at p in path is used, its
// declaration included.
func (c *Client) References(ctx context.Context, path, text string, p Position) ([]Location, error) {
	s, raw, err := c.request(ctx, path, text, "textDocument/references", func(s *session) any {
		at := s.at(path, text, p)
		return map[string]any{"textDocument": at.TextDocument, "position": at.Position, "context": map[string]bool{"includeDeclaration": true}}
	})
	if err != nil {
		return nil, err
	}
	return s.locations(raw)
}

// Hover returns what the server says about the symbol at p in path.
func (c *Client) Hover(ctx context.Context, path, text string, p Position) (string, error) {
	_, raw, err := c.request(ctx, path, text, "textDocument/hover", func(s *session) any { return s.at(path, text, p) })
	if err != nil {
		return "", err
	}
	var h *struct {
		Contents hoverContents `json:"contents"`
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return "", fmt.Errorf("lsp: hover: %w", err)
	}
	if h == nil {
		return "", nil
	}
	return string(h.Contents), nil
}

// Symbols returns the outline of path.
func (c *Client) Symbols(ctx context.Context, path, text string) ([]Symbol, error) {
	s, raw, err := c.request(ctx, path, text, "textDocument/documentSymbol", func(*session) any {
		return map[string]any{"textDocument": documentID{URI: fileURI(path)}}
	})
	if err != nil {
		return nil, err
	}
	// Either form may come: SymbolInformation has a location, DocumentSymbol children.
	var items []struct {
		documentSymbol
		Location *location `json:"location"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("lsp: symbols: %w", err)
	}
	var out []Symbol
	var walk func(d documentSymbol, depth int)
	walk = func(d documentSymbol, depth int) {
		if len(out) >= maxResults {
			return
		}
		out = append(out, Symbol{Name: d.Name, Kind: kindName(d.Kind), Depth: depth,
			Location: s.location(location{URI: fileURI(path), Range: d.SelectionRange})})
		for _, ch := range d.Children {
			walk(ch, depth+1)
		}
	}
	for _, it := range items {
		if it.Location != nil {
			it.SelectionRange = it.Location.Range
		}
		walk(it.documentSymbol, 0)
	}
	return out, nil
}

// WorkspaceSymbols returns symbols matching query from the server for
// path's language, or from every running server when path is "".
func (c *Client) WorkspaceSymbols(ctx context.Context, query, path string) ([]Symbol, error) {
	var sessions []*session
	if path != "" {
		s, err := c.session(path)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, s)
	} else {
		c.mu.Lock()
		for _, s := range c.running {
			select {
			case <-s.ready:
				if s.err == nil {
					sessions = append(sessions, s)
				}
			default: // still starting
			}
		}
		c.mu.Unlock()
		if len(sessions) == 0 {
			return nil, errors.New("lsp: no language server is running; name a file of the language to search")
		}
	}
	var out []Symbol
	var errs []error
	for _, s := range sessions {
		raw, err := s.conn.call(ctx, "workspace/symbol", map[string]string{"query": query})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var items []symbolInformation
		if err := json.Unmarshal(raw, &items); err != nil {
			errs = append(errs, fmt.Errorf("lsp: workspace symbols: %w", err))
			continue
		}
		for _, it := range items {
			out = append(out, Symbol{Name: it.Name, Kind: kindName(it.Kind), Container: it.ContainerName, Location: s.location(it.Location)})
		}
	}
	if len(out) == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return out[:min(len(out), maxResults)], nil
}

// Diagnostics returns the problems the server reports in path once it
// has looked at text, waiting at most wait for that. settled is false
// when it had not reported on this text in time: they may be older.
func (c *Client) Diagnostics(ctx context.Context, path, text string, wait time.Duration) (_ []Diagnostic, settled bool, _ error) {
	s, err := c.open(path, text)
	if err != nil {
		return nil, false, err
	}
	uri := fileURI(path)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		s.mu.Lock()
		d, pub, found := s.docs[uri], s.pub, s.diags[uri]
		open, fresh := d != nil, d != nil && d.fresh // a closed file, to make room for others, is not waited for
		s.mu.Unlock()
		if !open || fresh {
			return s.diagnostics(text, found), fresh, nil
		}
		select {
		case <-pub:
		case <-timer.C:
			return s.diagnostics(text, found), false, nil
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
}

// diagnostics converts a file's diagnostics, columns counted in text.
func (s *session) diagnostics(text string, ds []diagnostic) []Diagnostic {
	out := make([]Diagnostic, 0, len(ds))
	for _, d := range ds {
		at := d.Range.Start
		out = append(out, Diagnostic{
			Position: Position{Line: at.Line, Column: s.enc.runes(line(text, at.Line), at.Character)},
			Severity: severityName(d.Severity), Message: d.Message, Source: d.Source,
		})
	}
	return out
}

// locations decodes a definition or references answer: null, one
// location, a list of them, or a list of location links.
func (s *session) locations(raw json.RawMessage) ([]Location, error) {
	if string(raw) == "null" || len(raw) == 0 {
		return nil, nil
	}
	var one location
	if json.Unmarshal(raw, &one) == nil && one.URI != "" {
		return []Location{s.location(one)}, nil
	}
	var many []struct {
		location
		locationLink
	}
	if err := json.Unmarshal(raw, &many); err != nil {
		return nil, fmt.Errorf("lsp: locations: %w", err)
	}
	out := make([]Location, 0, min(len(many), maxResults))
	for _, m := range many[:min(len(many), maxResults)] {
		if m.URI == "" { // a link
			m.location = location{URI: m.TargetURI, Range: m.TargetSelectionRange}
		}
		out = append(out, s.location(m.location))
	}
	return out, nil
}

// location converts a server's location, its column exact when the
// client has the file's text.
func (s *session) location(l location) Location {
	s.mu.Lock()
	d := s.docs[l.URI]
	s.mu.Unlock()
	col := l.Range.Start.Character
	if d != nil {
		col = s.enc.runes(line(d.text, l.Range.Start.Line), col)
	}
	return Location{Path: uriPath(l.URI), Position: Position{Line: l.Range.Start.Line, Column: col}}
}

// Close ends every server: an orderly shutdown, then a kill.
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	sessions := slices.Collect(maps.Values(c.running))
	c.running = map[string]*session{}
	c.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Go(func() {
			<-s.ready
			if s.err == nil {
				ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
				defer cancel()
				if _, err := s.conn.call(ctx, "shutdown", nil); err == nil {
					if err := s.conn.notifyServer("exit", nil); err != nil {
						slog.Debug("lsp: exit", "err", err)
					}
				}
				s.stop()
			}
		})
	}
	wg.Wait()
	return nil
}

// stop closes the connection and ends the process.
func (s *session) stop() {
	s.conn.close()
	if err := proc.KillGroup(s.cmd); err != nil {
		slog.Debug("lsp: kill", "err", err)
	}
	if err := s.cmd.Wait(); err != nil {
		slog.Debug("lsp: server ended", "err", err)
	}
}
