package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	if err != nil || !strings.Contains(list, "sets the address, key or sign-in of anthropic, work") || !strings.Contains(list, llmTrustCommand(root)) {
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
		out, err := printed(t, func() error { return trustLLM(root, strings.NewReader(refused.answer), refused.terminal) })
		if err == nil || !strings.Contains(err.Error(), "not trusted") || !strings.Contains(out, "  work: address https://work.test, key from WORK_TEST_KEY\n") {
			t.Errorf("answer %q at a terminal %v: %v, %q; want the routes shown and the file not trusted", refused.answer, refused.terminal, err, out)
		}
		if cfg, _ := llmconfig.Resolve(root); cfg.Untrusted() == nil {
			t.Fatalf("answer %q at a terminal %v trusted the file", refused.answer, refused.terminal)
		}
	}
	out, err := printed(t, func() error { return trustLLM(root, strings.NewReader("yes\n"), true) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Trust this file? [y/N] Trusted .project/llm.json in " + root, "  anthropic: address https://proxy.test/v1\n", "  work: address https://work.test, key from WORK_TEST_KEY\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("nib llm trust printed %q; want %q", out, want)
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
	// An editor session is not refused for the hold.
	if _, err := openACP(t.Context(), acp.OpenRequest{Dir: root, SignIn: true}, choices{}); errors.Is(err, acp.ErrAuthRequired) || errors.Is(err, llmconfig.ErrUntrusted) {
		t.Errorf("an editor session: %v; want it opened signed out", err)
	}
	resolved, provider, err := startProvider(root)
	if err != nil || provider != (noProvider{}) || resolved.Profile != "anthropic" {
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
