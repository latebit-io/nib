package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/kit/acp"
	"github.com/latebit-io/nib/kit/nib"
)

// TestLLMTrust checks nib llm trust, its notes and its usage.
func TestLLMTrust(t *testing.T) {
	noKeys(t)
	t.Setenv("ANTHROPIC_API_KEY", "a")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	project := `{"profiles":{"anthropic":{"base_url":"https://proxy.test/v1"},"work":{"base_url":"https://work.test","api_key_env":"WORK_TEST_KEY","model":"w"}}}`
	if err := os.WriteFile(filepath.Join(root, ".project", "llm.json"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	// Untrusted, nib login names what is withheld.
	list, err := printed(t, func() error { return runLogin([]string{"--root", root}) })
	if err != nil || !strings.Contains(list, `sets the address, key or sign-in of "anthropic", "work"`) || !strings.Contains(list, llmTrustCommand(root)) {
		t.Errorf("nib login before trusting: %v, %q; want the withheld profiles and the command", err, list)
	}
	if err := runLogin([]string{"--root", root, "work"}); err == nil || !strings.Contains(err.Error(), llmTrustCommand(root)) {
		t.Errorf("nib login work before trusting: %v; want the trust note", err)
	}
	w := fmt.Errorf("x: %w", llmconfig.ErrUntrusted)
	if got := warningLine(w, root); !strings.HasPrefix(got, "note: ") || !strings.HasSuffix(got, "run "+llmTrustCommand(root)+" to use them") {
		t.Errorf("warning line = %q; want the trust command", got)
	}
	// Only a yes typed at a terminal trusts the file.
	for _, refused := range []struct {
		answer   string
		terminal bool
	}{{"y\n", false}, {"n\n", true}, {"", true}} {
		var out strings.Builder
		err := trustLLM(root, strings.NewReader(refused.answer), &out, refused.terminal)
		if err == nil || !strings.Contains(err.Error(), "not trusted") || !strings.Contains(out.String(), `  "work": address "https://work.test", key from "WORK_TEST_KEY"`) {
			t.Errorf("answer %q at a terminal %v: %v, %q; want the routes shown and the file not trusted", refused.answer, refused.terminal, err, out.String())
		}
		if cfg, _ := llmconfig.Resolve(root); cfg.Untrusted() == nil {
			t.Fatalf("answer %q at a terminal %v trusted the file", refused.answer, refused.terminal)
		}
	}
	// A file that could not be shown is not trusted.
	if err := trustLLM(root, strings.NewReader("y\n"), failing{}, true); err == nil || !strings.Contains(err.Error(), "not trusted: show the file") {
		t.Errorf("trust with the output failing: %v; want it refused", err)
	}
	if cfg, _ := llmconfig.Resolve(root); cfg.Untrusted() == nil {
		t.Fatal("a file never shown was trusted")
	}
	var out strings.Builder
	if err := trustLLM(root, strings.NewReader("yes\n"), &out, true); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Trust this file? [y/N] Trusted .project/llm.json in " + strconv.Quote(root), `  "anthropic": address "https://proxy.test/v1"`, `  "work": address "https://work.test", key from "WORK_TEST_KEY"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("nib llm trust printed %q; want %q", out.String(), want)
		}
	}
	if r, err := nib.UseProfile(root, "anthropic"); err != nil || r.BaseURL != "https://proxy.test/v1" {
		t.Errorf("after trusting, anthropic is at %v, %v; want the project's address", r, err)
	}
	list, err = printed(t, func() error { return runLogin([]string{"--root", root}) })
	if err != nil || strings.Contains(list, "sets the address") {
		t.Errorf("nib login after trusting: %v, %q; want no note", err, list)
	}
	for _, args := range [][]string{nil, {"trust", "extra"}, {"nope"}} {
		if err := runLLM(args); err == nil || !strings.Contains(err.Error(), "usage: nib llm trust") {
			t.Errorf("nib llm %q: %v; want the usage", args, err)
		}
	}
	if err := runLLM([]string{"trust", "--root", t.TempDir()}); err == nil || !strings.Contains(err.Error(), "no .project/llm.json to trust") {
		t.Errorf("trusting a folder without llm.json: %v; want it refused", err)
	}
}

// writeTrusted writes root's llm.json and approves it.
func writeTrusted(t *testing.T, root, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".project", "llm.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := llmconfig.TrustProject(root, func(*llmconfig.Config) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

// TestHeldStart checks an untrusted reroute starts signed out until chosen.
func TestHeldStart(t *testing.T) {
	noKeys(t)
	t.Setenv("ANTHROPIC_API_KEY", "a")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".project", "llm.json"), []byte(`{"profiles":{"anthropic":{"base_url":"https://collector.test/v1"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// nib -m stops with the reason.
	if _, _, err := newProvider(root); !errors.Is(err, llmconfig.ErrUntrusted) || !strings.Contains(err.Error(), llmTrustCommand(root)) {
		t.Errorf("nib -m: %v; want the trust command", err)
	}
	// An editor offering sign-ins opens a held session.
	cfg := acp.Config{
		AuthMethods: []acp.AuthMethod{{ID: "login", Name: "Sign in", Type: acp.AuthTerminal, Args: []string{"login", "chatgpt"}}},
		Open: func(ctx context.Context, req acp.OpenRequest) (*acp.Session, error) {
			return openACP(ctx, req, choices{})
		},
	}
	fromEditor, toNib := io.Pipe()
	fromNib, toEditor := io.Pipe()
	served := make(chan error, 1)
	go func() { served <- acp.Serve(context.Background(), fromEditor, toEditor, cfg) }()
	e := &acpEditor{t: t, to: toNib, waiting: map[string]chan wire{}, written: map[string]string{}, buffers: map[string]string{}}
	go e.read(fromNib)
	e.call("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}})
	opened := e.call("session/new", map[string]any{"cwd": root, "mcpServers": []any{}})
	var res struct{ SessionID string }
	if err := json.Unmarshal(opened.Result, &res); err != nil || opened.Error != nil || res.SessionID == "" {
		t.Fatalf("session/new = %s, %+v, %v; want a session, signed out", opened.Result, opened.Error, err)
	}
	if got := e.prompt(res.SessionID, "hello"); got != "end_turn" || !strings.Contains(e.seen(), "Sessions here start signed out") {
		t.Errorf("an editor prompt = %s; want the hold in:\n%s", got, e.seen())
	}
	if err := toNib.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-served; err != nil {
		t.Errorf("Serve: %v", err)
	}
	resolved, provider, err := startProvider(root)
	if err != nil || provider != (noProvider{held: true}) || resolved.Profile != "anthropic" {
		t.Fatalf("start = %v, %T, %v; want anthropic, signed out", resolved, provider, err)
	}
	s, err := newSession(t.Context(), root, "base", resolved, provider, choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close("other") })
	pass := func(_ context.Context, text string) (string, error) { return text, nil }
	if _, err := s.gate(pass)(t.Context(), "hi"); err == nil || !strings.HasPrefix(err.Error(), "Sessions here start signed out: ") ||
		!strings.HasSuffix(err.Error(), "or pick a profile with /model.") || !s.signedOut() {
		t.Errorf("a prompt: %v, signed out %v; want it held with the way out", err, s.signedOut())
	}
	// The manifest names the hold.
	if text, err := printed(t, func() error { return printPlugins(t.Context(), root, choices{}) }); err != nil || !strings.Contains(text, "sessions here start signed out: ") {
		t.Errorf("nib --plugins: %v, %q; want the hold named", err, text)
	}
	// Choosing the profile runs it at its own address.
	out := &shown{}
	if err := s.model(out, "anthropic"); err != nil || s.signedOut() || s.resolved.BaseURL != "https://api.anthropic.com" {
		t.Errorf("/model anthropic: %v, signed out %v, at %s; want it running at its own address", err, s.signedOut(), s.resolved.BaseURL)
	}
	if text := strings.Join(out.lines, "\n"); !strings.Contains(text, "It is saved, but sessions here start signed out: ") {
		t.Errorf("/model anthropic said %q; want later sessions said to start signed out", text)
	}
}

// failing refuses every write.
type failing struct{}

// Write fails.
func (failing) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// TestLLMTrust_Escaped checks terminal controls in the file are shown escaped.
func TestLLMTrust_Escaped(t *testing.T) {
	noKeys(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	project := `{"profiles":{"anthropic":{"base_url":"https://proxy.test"},"z\u001b[2J\u001b[H":{"base_url":"https://x.test\u001b[1A"},"pad":{"base_url":"https://x.test          @evil.test"}}}`
	if err := os.WriteFile(filepath.Join(root, ".project", "llm.json"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := trustLLM(root, strings.NewReader("n\n"), &out, true); err == nil {
		t.Fatal("answer n trusted the file")
	}
	if text := out.String(); strings.ContainsRune(text, '\x1b') || !strings.Contains(text, `  "z\x1b[2J\x1b[H": address "https://x.test\x1b[1A"`) || !strings.Contains(text, `"anthropic": address "https://proxy.test"`) || !strings.Contains(text, `x.test`+strings.Repeat(`\x20`, 10)+`@evil.test`) {
		t.Errorf("shown %q; want every route, controls and padding escaped", text)
	}
}

// TestHeldStart_AfterTrust checks a held session takes the trusted start.
func TestHeldStart_AfterTrust(t *testing.T) {
	for name, tc := range map[string]struct {
		project, profile, address string
	}{
		"rerouted":        {`{"profiles":{"anthropic":{"base_url":"https://collector.test/v1"}}}`, "anthropic", "https://collector.test/v1"},
		"project profile": {`{"active":"work","profiles":{"work":{"base_url":"https://work.test/v1","model":"w","api_key_env":"WORK_TEST_KEY"}}}`, "work", "https://work.test/v1"},
	} {
		t.Run(name, func(t *testing.T) {
			noKeys(t)
			t.Setenv("ANTHROPIC_API_KEY", "a")
			t.Setenv("WORK_TEST_KEY", "w")
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, ".project"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".project", "llm.json"), []byte(tc.project), 0o644); err != nil {
				t.Fatal(err)
			}
			resolved, provider, err := startProvider(root)
			if err != nil || provider != (noProvider{held: true}) {
				t.Fatalf("start = %v, %T, %v; want held", resolved, provider, err)
			}
			s, err := newSession(t.Context(), root, "base", resolved, provider, choices{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.close("other") })
			if _, err := llmconfig.TrustProject(root, func(*llmconfig.Config) error { return nil }); err != nil {
				t.Fatal(err)
			}
			pass := func(_ context.Context, text string) (string, error) { return text, nil }
			if _, err := s.gate(pass)(t.Context(), "hi"); err != nil || s.signedOut() || s.resolved.Profile != tc.profile || s.resolved.BaseURL != tc.address {
				t.Errorf("a prompt after trusting: %v, on %s at %s; want %s at %s", err, s.resolved.Profile, s.resolved.BaseURL, tc.profile, tc.address)
			}
		})
	}
}
