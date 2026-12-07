package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/latebit-io/nib/ai/llmconfig"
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
	out, err := printed(t, func() error { return runLLM([]string{"trust", "--root", root}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Trusted .project/llm.json in " + root, "  anthropic: address https://proxy.test/v1\n", "  work: address https://work.test, key from WORK_TEST_KEY\n"} {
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
	if _, err := llmconfig.TrustProject(root); err != nil {
		t.Fatal(err)
	}
}
