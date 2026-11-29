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

	"github.com/latebit-io/nib/kit/internal/jsonrpc"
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
	ctx     context.Context // ended by Close, so a start that hangs ends too
	cancel  context.CancelFunc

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
	conn   *jsonrpc.Conn
	enc    encoding
	stderr *proc.HeadTailWriter

	mu       sync.Mutex
	docs     map[string]*document // by URI
	used     []string             // open URIs, least recently used first
	diags    map[string][]diagnostic
	diagsFor map[string]int // the version each URI's diagnostics are for
	last     map[string]int // the last version each URI had, kept past a close
	pub      chan struct{}  // closed and replaced at each publish
}

// document is a file as the server was last told it.
type document struct {
	version int
	text    string
}

// New returns a client for the project at root, using the first of
// servers that serves a file's extension. No server starts until used.
func New(root string, servers []Server) *Client {
	ctx, cancel := context.WithCancel(context.Background())
	return &Client{root: root, servers: servers, ctx: ctx, cancel: cancel, running: map[string]*session{}}
}

// Serves reports whether a server is configured for path.
func (c *Client) Serves(path string) bool {
	_, ok := serverFor(c.servers, path)
	return ok
}

// session returns the server for path's language, started on first use.
// A caller whose ctx ends stops waiting; the start goes on for the others.
func (c *Client) session(ctx context.Context, path string) (*session, error) {
	conf, ok := serverFor(c.servers, path)
	if !ok {
		return nil, fmt.Errorf("lsp: no language server for %s files", cmp.Or(filepath.Ext(path), filepath.Base(path)))
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("lsp: %w", jsonrpc.ErrClosed)
	}
	s, started := c.running[conf.Language]
	if !started {
		s = &session{ready: make(chan struct{}), conf: conf}
		c.running[conf.Language] = s
	}
	c.mu.Unlock()
	if !started {
		// One start per language, on its own deadline, whoever asked first.
		go func() {
			s.err = s.start(c.ctx, c.root)
			close(s.ready)
		}()
	}
	select {
	case <-s.ready:
		return s, s.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// start runs the server and completes the handshake.
func (s *session) start(stop context.Context, root string) (err error) {
	s.docs, s.diags, s.diagsFor, s.last, s.pub = map[string]*document{}, map[string][]diagnostic{}, map[string]int{}, map[string]int{}, make(chan struct{})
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
	s.conn.OnNotification("textDocument/publishDiagnostics", s.published)
	s.answer(root)
	s.conn.Start()
	ctx, cancel := context.WithTimeout(stop, startTimeout)
	defer cancel()
	raw, err := s.conn.Call(ctx, "initialize", initializeParams(root))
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
	if err := s.conn.Notify("initialized", struct{}{}); err != nil {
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
	nothing := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
	s.conn.OnRequest("client/registerCapability", nothing)
	s.conn.OnRequest("client/unregisterCapability", nothing)
	s.conn.OnRequest("window/workDoneProgress/create", nothing)
	s.conn.OnRequest("workspace/configuration", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return make([]any, len(p.Items)), nil // no settings: each server's defaults
	})
	s.conn.OnRequest("workspace/workspaceFolders", func(context.Context, json.RawMessage) (any, error) { return folders(root), nil })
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
// Diagnostics for text the client has since changed are dropped.
func (s *session) published(raw json.RawMessage) {
	var p publishParams
	if err := json.Unmarshal(raw, &p); err != nil {
		slog.Debug("lsp: diagnostics that do not parse", "err", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	version := 0
	if d := s.docs[p.URI]; d != nil {
		version = d.version // a server that names no version speaks of the latest
	}
	if p.Version != nil {
		if *p.Version < version {
			return
		}
		version = *p.Version
	}
	s.diags[p.URI], s.diagsFor[p.URI] = p.Diagnostics, version
	close(s.pub)
	s.pub = make(chan struct{})
}

// Sync tells path's server its text, starting the server if needed: a
// change made known before its diagnostics are waited for lets servers
// check several files together.
func (c *Client) Sync(ctx context.Context, path, text string) error {
	_, _, err := c.open(ctx, path, text)
	return err
}

// Drop tells the server that has path open that it is gone, deleted or
// moved. A server not running, or without the file open, has nothing to drop.
func (c *Client) Drop(path string) error {
	conf, ok := serverFor(c.servers, path)
	if !ok {
		return nil
	}
	c.mu.Lock()
	s := c.running[conf.Language]
	c.mu.Unlock()
	if s == nil {
		return nil
	}
	select {
	case <-s.ready:
	default:
		return nil // still starting: nothing is open yet
	}
	if s.err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.docs[fileURI(path)] == nil {
		return nil
	}
	return s.closeDoc(fileURI(path))
}

// open tells path's server its text and returns the version it has.
func (c *Client) open(ctx context.Context, path, text string) (*session, int, error) {
	s, err := c.session(ctx, path)
	if err != nil {
		return nil, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.sync(path, text)
	return s, v, err
}

// sync, with s.mu held, opens or changes path to text, closing the least
// recently used first so no more than maxOpen are open. State changes only
// once a notice is queued, so a send that failed is tried again later.
func (s *session) sync(path, text string) (int, error) {
	uri := fileURI(path)
	// Versions only grow, past a close too: a wait for one text must not
	// take the diagnostics of another opened since under the same number.
	next := s.last[uri] + 1
	switch d := s.docs[uri]; {
	case d == nil:
		// Room first: a file opened past the limit would stay past it.
		for len(s.used) >= maxOpen {
			if err := s.closeDoc(s.used[0]); err != nil {
				return 0, err
			}
		}
		if err := s.conn.Notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{"uri": uri, "languageId": languageID(s.conf, path), "version": next, "text": text},
		}); err != nil {
			return 0, err
		}
		s.docs[uri], s.last[uri] = &document{version: next, text: text}, next
	case d.text != text:
		if err := s.conn.Notify("textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": next},
			"contentChanges": []map[string]string{{"text": text}},
		}); err != nil {
			return 0, err
		}
		d.version, d.text, s.last[uri] = next, text, next
	}
	s.used = append(slices.DeleteFunc(s.used, func(u string) bool { return u == uri }), uri)
	return s.docs[uri].version, nil
}

// closeDoc, with s.mu held, closes one open document.
func (s *session) closeDoc(uri string) error {
	if err := s.conn.Notify("textDocument/didClose", map[string]any{"textDocument": documentID{URI: uri}}); err != nil {
		return err
	}
	delete(s.docs, uri)
	delete(s.diags, uri)
	delete(s.diagsFor, uri)
	s.used = slices.DeleteFunc(s.used, func(u string) bool { return u == uri })
	return nil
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

// request syncs path's text and queues method with the params built for
// its server, together: no other text for path comes between them. The
// response is waited for after.
func (c *Client) request(ctx context.Context, path, text, method string, params func(*session) any) (*session, json.RawMessage, error) {
	s, err := c.session(ctx, path)
	if err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	var call jsonrpc.Pending
	if _, err = s.sync(path, text); err == nil {
		call, err = s.conn.Begin(method, params(s))
	}
	s.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	raw, err := call.Wait(ctx)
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
		s, err := c.session(ctx, path)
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
		raw, err := s.conn.Call(ctx, "workspace/symbol", map[string]string{"query": query})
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

// Diagnostics returns path's problems once the server has looked at text,
// waiting at most wait. settled means they are for this text; otherwise on
// a timeout the last reported, and none if path changed or closed meanwhile.
func (c *Client) Diagnostics(ctx context.Context, path, text string, wait time.Duration) (_ []Diagnostic, settled bool, _ error) {
	s, version, err := c.open(ctx, path, text)
	if err != nil {
		return nil, false, err
	}
	uri := fileURI(path)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		s.mu.Lock()
		d, pub, found, forVersion := s.docs[uri], s.pub, s.diags[uri], s.diagsFor[uri]
		current := d != nil && d.version == version
		s.mu.Unlock()
		switch {
		case !current:
			return nil, false, nil
		case forVersion >= version:
			return s.diagnostics(text, found), true, nil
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
	text, synced := "", false
	if d := s.docs[l.URI]; d != nil {
		text, synced = d.text, true // copied under the lock: a sync may replace it
	}
	s.mu.Unlock()
	col := l.Range.Start.Character
	if synced {
		col = s.enc.runes(line(text, l.Range.Start.Line), col)
	}
	return Location{Path: uriPath(l.URI), Position: Position{Line: l.Range.Start.Line, Column: col}}
}

// Close ends every server: an orderly shutdown, then a kill.
func (c *Client) Close() error {
	c.cancel() // a server still starting gives up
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
				if _, err := s.conn.Call(ctx, "shutdown", nil); err == nil {
					if err := s.conn.Notify("exit", nil); err != nil {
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
	s.conn.Close()
	if err := proc.KillGroup(s.cmd); err != nil {
		slog.Debug("lsp: kill", "err", err)
	}
	if err := s.cmd.Wait(); err != nil {
		slog.Debug("lsp: server ended", "err", err)
	}
}
