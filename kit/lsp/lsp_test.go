package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain runs a fake language server when asked.
func TestMain(m *testing.M) {
	if os.Getenv("NIB_LSP_FAKE") == "1" {
		fakeServer()
		return
	}
	os.Exit(m.Run())
}

// fakeServer speaks UTF-16, requests configuration and reports one diagnostic.
func fakeServer() {
	c := newConn(os.Stdin, os.Stdout)
	done := make(chan struct{})
	c.OnRequest("initialize", func(ctx context.Context, _ json.RawMessage) (any, error) {
		raw, err := c.Call(ctx, "workspace/configuration", map[string]any{"items": []any{map[string]any{}, map[string]any{}}})
		var got []any
		if err != nil || json.Unmarshal(raw, &got) != nil || len(got) != 2 {
			return nil, errors.New("the client did not answer workspace/configuration")
		}
		return map[string]any{"capabilities": map[string]any{"positionEncoding": "utf-16"}}, nil
	})
	publish := func(raw json.RawMessage) {
		var p struct {
			TextDocument struct {
				URI     string `json:"uri"`
				Version int    `json:"version"`
				Text    string `json:"text"`
			} `json:"textDocument"`
			ContentChanges []struct {
				Text string `json:"text"`
			} `json:"contentChanges"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return
		}
		text := p.TextDocument.Text
		if len(p.ContentChanges) > 0 {
			text = p.ContentChanges[0].Text
		}
		first := line(text, 0)
		at := utf16Units.units(first, len([]rune(first[:strings.Index(first, "x")])))
		_ = c.Notify("textDocument/publishDiagnostics", map[string]any{ // notify error dropped
			"uri": p.TextDocument.URI, "version": p.TextDocument.Version,
			"diagnostics": []any{map[string]any{"range": span{Start: position{0, at}, End: position{0, at + 1}}, "severity": 1, "message": "x is undefined"}},
		})
	}
	c.OnNotification("textDocument/didOpen", publish)
	c.OnNotification("textDocument/didChange", publish)
	c.OnRequest("textDocument/definition", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p positionParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return []any{location{URI: p.TextDocument.URI, Range: span{Start: p.Position, End: p.Position}}}, nil
	})
	c.OnRequest("textDocument/hover", func(context.Context, json.RawMessage) (any, error) {
		return map[string]any{"contents": []any{"plain", map[string]string{"language": "go", "value": "func x()"}}}, nil
	})
	c.OnRequest("shutdown", func(context.Context, json.RawMessage) (any, error) { return nil, nil })
	c.OnNotification("exit", func(json.RawMessage) { close(done) })
	c.Start()
	<-done
}

// TestClient_FakeServer checks server requests, UTF-16 columns and diagnostics.
func TestClient_FakeServer(t *testing.T) {
	t.Setenv("NIB_LSP_FAKE", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	path := filepath.Join(root, "a.fake")
	c := New(root, []Server{{Language: "fake", Command: exe, Extensions: []string{".fake"}}})
	defer func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx := context.Background()
	text := "é😀x := 1\n"
	diags, settled, err := c.Diagnostics(ctx, path, text, 5*time.Second)
	if err != nil || !settled || len(diags) != 1 || diags[0].Column != 2 || diags[0].Severity != "error" {
		t.Fatalf("diagnostics = %+v, settled %v, %v; want one error at rune 2", diags, settled, err)
	}
	locs, err := c.Definition(ctx, path, text, Position{Line: 0, Column: 2})
	if err != nil || len(locs) != 1 || locs[0].Path != path || locs[0].Column != 2 {
		t.Errorf("definition = %+v, %v; want the same place back", locs, err)
	}
	changed := "ab x\n"
	diags, settled, err = c.Diagnostics(ctx, path, changed, 5*time.Second)
	if err != nil || !settled || len(diags) != 1 || diags[0].Column != 3 {
		t.Errorf("after a change: %+v, settled %v, %v; want the new text's diagnostic", diags, settled, err)
	}
	if h, err := c.Hover(ctx, path, changed, Position{}); err != nil || h != "plain\n\nfunc x()" {
		t.Errorf("hover = %q, %v", h, err)
	}
	if _, err := c.Definition(ctx, filepath.Join(root, "b.other"), "", Position{}); err == nil {
		t.Error("a file no server serves must be an error")
	}
}

// TestEncoding checks rune and server-unit columns convert both ways.
func TestEncoding(t *testing.T) {
	text := "é😀x"
	for _, tc := range []struct {
		enc  encoding
		want int
	}{{utf32Units, 2}, {utf16Units, 3}, {utf8Units, 6}} {
		if got := tc.enc.units(text, 2); got != tc.want {
			t.Errorf("%s units = %d; want %d", tc.enc, got, tc.want)
		}
		if got := tc.enc.runes(text, tc.want); got != 2 {
			t.Errorf("%s runes = %d; want 2", tc.enc, got)
		}
	}
}

// TestLoad checks reading a list and rejecting incomplete servers.
func TestLoad(t *testing.T) {
	dir := t.TempDir()
	if got, err := Load(filepath.Join(dir, "none.json")); err != nil || got != nil {
		t.Errorf("missing file: %v, %v", got, err)
	}
	good := filepath.Join(dir, "lsp.json")
	if err := os.WriteFile(good, []byte(`{"servers":{"python":{"command":"pyright-langserver","args":["--stdio"],"extensions":[".py"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(good)
	if err != nil || len(got) != 1 || got[0].Language != "python" || got[0].Args[0] != "--stdio" {
		t.Errorf("Load = %+v, %v", got, err)
	}
	if s, ok := serverFor(got, "/x/main.PY"); !ok || s.Command != "pyright-langserver" {
		t.Errorf("serverFor = %+v, %v", s, ok)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"servers":{"x":{"command":"x"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad); err == nil {
		t.Error("a server without extensions must be refused")
	}
}

// TestClient_ClosesTheLeastUsed checks the least recently used file closes.
func TestClient_ClosesTheLeastUsed(t *testing.T) {
	t.Setenv("NIB_LSP_FAKE", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	c := New(root, []Server{{Language: "fake", Command: exe, Extensions: []string{".fake"}}})
	defer func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	}()
	name := func(i int) string { return filepath.Join(root, strings.Repeat("f", i+1)+".fake") }
	for i := range maxOpen + 1 {
		if err := c.Sync(t.Context(), name(i), "x\n"); err != nil {
			t.Fatal(err)
		}
	}
	s := c.running["fake"]
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.docs) != maxOpen || s.docs[fileURI(name(0))] != nil || s.docs[fileURI(name(maxOpen))] == nil {
		t.Errorf("%d documents open; want %d, the first closed", len(s.docs), maxOpen)
	}
}

// TestLanguageID checks a file opens under its own language.
func TestLanguageID(t *testing.T) {
	ts := Server{Language: "typescript"}
	for path, want := range map[string]string{"a.ts": "typescript", "b.tsx": "typescriptreact", "c.js": "javascript"} {
		if got := languageID(ts, path); got != want {
			t.Errorf("languageID(%s) = %s; want %s", path, got, want)
		}
	}
}
