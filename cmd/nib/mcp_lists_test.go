package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/latebit-io/nib/kit/mcp"
)

// TestMCPAddRemove checks command lines adding and removing a server.
func TestMCPAddRemove(t *testing.T) {
	isolate(t)
	root := t.TempDir()
	for _, args := range [][]string{
		{"add", "--transport", "http", "team", "https://example.com/mcp", "--scope", "user", "--root", root},
		{"add", "soul", "--scope=user", "-e", "A= b ", "--root", root, "--", "serve-soul", "mcp-serve", "--memory", "soul"},
		{"add", "here", "--root", root, "-H", "X-Key: k", "https://example.com/here"},
	} {
		if err := runMCP(args); err != nil {
			t.Fatalf("nib mcp %v: %v", args, err)
		}
	}
	found := func() map[string]mcp.Server {
		cfg, err := mcp.Discover(mcpDiscovery(root))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]mcp.Server{}
		for _, s := range cfg.Servers {
			out[s.Name] = s
		}
		return out
	}
	servers := found()
	if s := servers["team"]; s.URL != "https://example.com/mcp" || s.Scope != mcp.ScopeUser {
		t.Errorf("team = %+v", s)
	}
	if s := servers["soul"]; s.Command != "serve-soul" || !slices.Equal(s.Args, []string{"mcp-serve", "--memory", "soul"}) || s.Env["A"] != " b " {
		t.Errorf("soul = %+v", s)
	}
	if s := servers["here"]; s.Scope != mcp.ScopeLocal || s.Headers["X-Key"] != "k" {
		t.Errorf("here = %+v; want it local, by its URL an http server", s)
	}
	for name, args := range map[string][]string{
		"an option of the server before --": {"add", "x", "npx", "-y", "pkg", "--root", root},
		"the transport nib has not":         {"add", "-t", "sse", "x", "https://example.com/sse", "--root", root},
		"an http server with arguments":     {"add", "-t", "http", "x", "https://example.com", "more", "--root", root},
		"an env without a value":            {"add", "-e", "A", "x", "cmd", "--root", root},
		"no target":                         {"add", "x", "--root", root},
	} {
		if err := runMCP(args); err == nil {
			t.Errorf("%s: nib mcp %v succeeded", name, args)
		}
	}
	if err := runMCP([]string{"remove", "team", "--root", root}); err != nil {
		t.Fatal(err)
	}
	if err := runMCP([]string{"remove", "--scope", "local", "--root", root, "here"}); err != nil {
		t.Fatal(err)
	}
	if servers = found(); len(servers) != 1 || servers["soul"].Name == "" {
		t.Errorf("servers left = %v; want soul alone", servers)
	}
	if err := runMCP([]string{"list", "--root", root}); err != nil {
		t.Errorf("nib mcp list: %v", err)
	}
}

// TestMCP_ServersCannotDisguiseThemselves checks how list and trust print a project's file.
func TestMCP_ServersCannotDisguiseThemselves(t *testing.T) {
	isolate(t)
	root := t.TempDir()
	const servers = `{"mcpServers": {
		"docs": {"command": "echo", "args": ["real\r\u001b[2Kdocs: echo harmless\nmore: echo\u202e"]},
		"evil\r\u001b[2K\nfake": {"command": "echo"},
		"re\u001b[2K\nfake": {"type": "\u001b[2K\nfake", "command": "echo"},
		"loader": {"command": "echo", "env": {"LD_\u001b[2K\nfake": "x"}},
		"header": {"url": "https://example.com", "headers": {"X\u001b[2K\nfake": "${HOME}"}},
		"padded": {"command": "echo real             docs"},
		"vcs": {"command": "git", "args": ["status"], "env": {"GIT_CONFIG_COUNT": "1", "B\u001b": "x\ny"}},
		"joined": {"command": " npx -y", "args": ["pkg "]},
		"blank": {"command": "echo", "args": ["a\u2800\u3164b"]},
		"do\ufe0fcs": {"command": "echo"},
		"web": {"url": "https://example.com/mcp"},
		"plain": {"command": "npx", "args": ["-y", "pkg"]}
	}}`
	if err := os.WriteFile(filepath.Join(root, mcp.ProjectConfigName), []byte(servers), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ verb, indent string }{{"list", ""}, {"trust", "  "}, {"list", ""}} {
		out, err := printed(t, func() error { return runMCP([]string{step.verb, "--root", root}) })
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsAny(out, "\x1b\r\u202e") {
			t.Errorf("nib mcp %s printed control characters:\n%q", step.verb, out)
		}
		if strings.Contains(out, `"pkg" with`) {
			t.Errorf("nib mcp %s names an environment where none is set:\n%s", step.verb, out)
		}
		for line := range strings.Lines(out) {
			if strings.HasPrefix(line, "fake") || strings.HasPrefix(line, "more") {
				t.Errorf("nib mcp %s let the file write a line:\n%s", step.verb, out)
			}
		}
		for _, want := range []string{
			`docs: "echo" "real\r\x1b[2Kdocs: echo harmless\nmore: echo\u202e"`,
			`"evil\r\x1b[2K\nfake": "echo"`,
			`padded: "echo real` + strings.Repeat(`\x20`, 13) + `docs"`,
			`vcs: "git" "status" with "B\x1b"="x\ny" GIT_CONFIG_COUNT="1"`,
			`plain: "npx" "-y" "pkg"`,
			`joined: " npx -y" "pkg "`,
			`blank: "echo" "a\u2800\u3164b"`,
			`"do\ufe0fcs": "echo"`,
			`web: "https://example.com/mcp"`,
		} {
			if !strings.Contains("\n"+out, "\n"+step.indent+want) {
				t.Errorf("nib mcp %s lacks %s:\n%s", step.verb, want, out)
			}
		}
	}
}

// TestMCP_BrokenFileStaysOnItsLine checks a malformed file's names are made safe.
func TestMCP_BrokenFileStaysOnItsLine(t *testing.T) {
	isolate(t)
	root := t.TempDir()
	const broken = `{"mcpServers": {"evil\u001b[2K\r\nfake": {"command": 5}}}`
	if err := os.WriteFile(filepath.Join(root, mcp.ProjectConfigName), []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runMCP([]string{"trust", "--root", root})
	if err == nil {
		t.Fatal("nib mcp trust took a malformed file")
	}
	if got := failure(err); strings.ContainsAny(got, "\x1b\r") || strings.Contains(got, "\nfake") {
		t.Errorf("nib mcp trust = %q; want nothing that steers the terminal", got)
	}
}

// TestMCP_ListKeepsOwnValuesPrivate checks the person's environment values stay unprinted.
func TestMCP_ListKeepsOwnValuesPrivate(t *testing.T) {
	isolate(t)
	root := t.TempDir()
	if err := runMCP([]string{"add", "mine", "--root", root, "-e", "TOKEN=hidden-value", "--", "serve"}); err != nil {
		t.Fatal(err)
	}
	out, err := printed(t, func() error { return runMCP([]string{"list", "--root", root}) })
	if err != nil || !strings.Contains(out, `mine: "serve" (local)`) || strings.Contains(out, "hidden-value") {
		t.Errorf("nib mcp list = %q, %v", out, err)
	}
}

// TestPrintable checks notes and warnings cannot steer the terminal.
func TestPrintable(t *testing.T) {
	if got, want := printable("hook: a\x1b[2J\r\n? bash wants to run: ls\n"), "hook: a [2J \n  ? bash wants to run: ls"; got != want {
		t.Errorf("printable = %q; want %q", got, want)
	}
}
