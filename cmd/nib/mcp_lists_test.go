package main

import (
	"slices"
	"testing"

	"github.com/latebit-io/nib/kit/mcp"
)

// TestMCPAddRemove: the command lines a plugin written for Claude Code
// gives keep a server and take it out again.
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
