package pluginstore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRebrandText: the agent's name and nib's variables are renamed; a
// name inside a longer one, another product, another program's variable,
// and in code anything but those variables stay.
func TestRebrandText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		mode renameMode
		want string
		n    int
	}{
		{"the product", "Memory for Claude Code. Restart Claude.", renameProse, "Memory for nib. Restart nib.", 2},
		{"possessive", "Claude's payload (Claude)", renameComment, "nib's payload (nib)", 2},
		{"variables", `"${CLAUDE_PLUGIN_ROOT}/x" $CLAUDE_PROJECT_DIR MY_CLAUDE_X`, renameCode, `"${NIB_PLUGIN_ROOT}/x" $NIB_PROJECT_DIR MY_CLAUDE_X`, 2},
		{"another program's variables", `$CLAUDE_CODE_OAUTH_TOKEN ${CLAUDE_CONFIG_DIR} $CLAUDE_PLUGIN_ROOTS`, renameProse, `$CLAUDE_CODE_OAUTH_TOKEN ${CLAUDE_CONFIG_DIR} $CLAUDE_PLUGIN_ROOTS`, 0},
		{"manifest directory", "see .claude-plugin/plugin.json", renameProse, "see .nib-plugin/plugin.json", 1},
		{"manifest directory in a path", `jq . "${CLAUDE_PLUGIN_ROOT}/.claude-plugin/plugin.json" x.claude-plugin .claude-plugins`, renameCode, `jq . "${NIB_PLUGIN_ROOT}/.nib-plugin/plugin.json" x.claude-plugin .claude-plugins`, 2},
		{"code", `c = Claude(); from sdk import Claude; [ "$a" = "Claude" ]`, renameCode, `c = Claude(); from sdk import Claude; [ "$a" = "Claude" ]`, 0},
		{"command in prose", "run `claude mcp list`", renameProse, "run `nib mcp list`", 1},
		{"command in a script", "claude mcp list; x --format claude", renameComment, "claude mcp list; x --format claude", 0},
		{"a value", "gate --format claude-pre", renameProse, "gate --format claude-pre", 0},
		{"addresses and paths", "https://claude.ai/x ~/.claude/settings.json @claude ../claude-code-knowledge", renameProse, "https://claude.ai/x ~/.claude/settings.json @claude ../claude-code-knowledge", 0},
		{"models and other products", "claude-sonnet-4-5, Claude Opus, Claude 4, Claude Desktop, CLAUDE.md", renameProse, "claude-sonnet-4-5, Claude Opus, Claude 4, Claude Desktop, CLAUDE.md", 0},
		{"nothing", "plain text", renameProse, "plain text", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, n := rebrandText(tc.in, tc.mode)
			if got != tc.want || n != tc.n {
				t.Errorf("rebrandText(%q) = %q, %d; want %q, %d", tc.in, got, n, tc.want, tc.n)
			}
		})
	}
}

// TestRebrandFile: in code only comments and JSON descriptions name the
// agent; the rest of a line is left to run as it was written.
func TestRebrandFile(t *testing.T) {
	for ext, tc := range map[string]struct{ in, want string }{
		".py":   {"# Ask Claude.\nc = Claude()\n  // Claude again\nx --format Claude\n", "# Ask nib.\nc = Claude()\n  // nib again\nx --format Claude\n"},
		".sh":   {"case $1 in\n  *Claude*) echo yes ;;\nesac\n", "case $1 in\n  *Claude*) echo yes ;;\nesac\n"},
		".json": {`{"description": "For \"Claude\" Code", "agent": "Claude", "command": "claude -p"}`, `{"description": "For \"nib\" Code", "agent": "Claude", "command": "claude -p"}`},
		".md":   {"Claude runs `claude`.\n```py\nfrom sdk import Claude\n```\n  ~~~\n  claude mcp add x\n  $ ls | claude -p\n  assert provider == \"claude\"\n  ~~~\nAsk Claude.\n", "nib runs `nib`.\n```py\nfrom sdk import Claude\n```\n  ~~~\n  nib mcp add x\n  $ ls | nib -p\n  assert provider == \"claude\"\n  ~~~\nAsk nib.\n"},
		".txt":  {"````md\n```py\nfrom sdk import Claude\n```\nfrom sdk import Claude\n````\nClaude.\n```python\nclaude = Client()\n```\n```\nclaude = Client()\nif ! claude mcp list; then sudo claude x; fi\nprintf x sudo claude\nDEBUG=1 A=b sudo claude mcp list\necho A=b claude\nPROVIDER=claude ./run\n```\n", "````md\n```py\nfrom sdk import Claude\n```\nfrom sdk import Claude\n````\nnib.\n```python\nclaude = Client()\n```\n```\nclaude = Client()\nif ! nib mcp list; then sudo nib x; fi\nprintf x sudo claude\nDEBUG=1 A=b sudo nib mcp list\necho A=b claude\nPROVIDER=claude ./run\n```\n"},
	} {
		if got, _ := rebrandFile(tc.in, ext); got != tc.want {
			t.Errorf("rebrandFile(%s) = %q; want %q", ext, got, tc.want)
		}
	}
}

// newTestStore opens an empty store that copies local sources for real.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// claudePluginDir writes a small plugin in Claude Code's form.
func claudePluginDir(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"notes","version":"1.0.0","description":"Notes for Claude Code"}`)
	writeFile(t, filepath.Join(src, "commands", "greet.md"), "Ask Claude to greet $1 from ${CLAUDE_PLUGIN_ROOT}.\n")
	writeFile(t, filepath.Join(src, "hooks", "run.sh"), "#!/bin/sh\n# Claude calls this.\nclaude --version\n")
	writeFile(t, filepath.Join(src, "logo.bin"), "Claude\x00Claude")
	if err := os.Chmod(filepath.Join(src, "hooks", "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(src, "commands", "greet.md"), 0o444); err != nil {
		t.Fatal(err)
	}
	return src
}

// TestInstall_RenamesClaudePlugin: a Claude Code plugin is nib's own in
// the store, and its source is left alone.
func TestInstall_RenamesClaudePlugin(t *testing.T) {
	src := claudePluginDir(t)
	store := newTestStore(t)
	p, err := store.Install(context.Background(), LocalSource(src), InstallOptions{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Renamed != 4 {
		t.Errorf("Renamed = %d; want 4 (manifest, command twice, the script's comment)", p.Renamed)
	}
	dir := store.SourceDir(p.ID)
	for file, want := range map[string]string{
		".nib-plugin/plugin.json": "Notes for nib",
		"commands/greet.md":       "Ask nib to greet $1 from ${NIB_PLUGIN_ROOT}.",
		"hooks/run.sh":            "# nib calls this.\nclaude --version",
		"logo.bin":                "Claude\x00Claude",
	} {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)))
		if err != nil || !strings.Contains(string(data), want) {
			t.Errorf("%s = %q, %v; want it to hold %q", file, data, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude-plugin")); err == nil {
		t.Error("the store's copy still has Claude Code's manifest directory")
	}
	if data, err := os.ReadFile(filepath.Join(src, "commands", "greet.md")); err != nil || !strings.Contains(string(data), "Ask Claude") {
		t.Errorf("the source was changed: %q, %v", data, err)
	}
	// The command file was read-only at its source and is still renamed.
	if info, err := os.Stat(filepath.Join(dir, "commands", "greet.md")); err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("the read-only file: %v, %v; want it kept read-only", info, err)
	}
	if info, err := os.Stat(filepath.Join(dir, "hooks", "run.sh")); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("the script lost its mode: %v, %v", info, err)
	}
}

// TestInstall_NibPluginUntouched: a plugin with nib's manifest directory
// is installed as it was written.
func TestInstall_NibPluginUntouched(t *testing.T) {
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".nib-plugin", "plugin.json"), `{"name":"compare","version":"1.0.0"}`)
	writeFile(t, filepath.Join(src, "commands", "versus.md"), "Compare nib with Claude Code.\n")
	store := newTestStore(t)
	p, err := store.Install(context.Background(), LocalSource(src), InstallOptions{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(store.SourceDir(p.ID), "commands", "versus.md"))
	if err != nil || p.Renamed != 0 || !strings.Contains(string(data), "with Claude Code") {
		t.Errorf("a nib plugin was renamed: %q, Renamed %d, %v", data, p.Renamed, err)
	}
}

// TestInstall_FromClaudeCode: a plugin Claude Code has installed is found
// by its name, installed from Claude Code's copy, and renamed.
func TestInstall_FromClaudeCode(t *testing.T) {
	src := claudePluginDir(t)
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	gone := filepath.Join(config, "gone")
	writeFile(t, filepath.Join(config, "plugins", "installed_plugins.json"), `{"version":2,"plugins":{
		"notes@official":[{"installPath":"`+gone+`","version":"0.9.0","lastUpdated":"2026-01-01T00:00:00Z"},
			{"installPath":"`+src+`","version":"1.0.0","lastUpdated":"2025-01-01T00:00:00Z"}],
		"lost@official":[{"installPath":"`+gone+`","version":"1.0.0"}]}}`)

	found, err := ClaudePlugins()
	if err != nil || len(found) != 1 || found[0].Ref() != "notes@official" || found[0].Dir != src {
		t.Fatalf("ClaudePlugins = %+v, %v; want notes@official alone, from the copy that is there", found, err)
	}
	t.Chdir(t.TempDir())
	source, err := InstallSource("notes")
	if err != nil || source.Type != SourceClaudeCode || source.Plugin != "notes@official" {
		t.Fatalf("InstallSource(notes) = %+v, %v", source, err)
	}
	store := newTestStore(t)
	p, err := store.Install(context.Background(), source, InstallOptions{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != "notes" || p.Pin != "1.0.0" || p.Renamed == 0 {
		t.Errorf("installed = %+v; want notes, pinned to Claude Code's version, renamed", p)
	}
	if _, err := InstallSource("nowhere"); err == nil {
		t.Error("InstallSource(nowhere): want an error for a name nothing has")
	}
}

// TestRebrand_LeavesLinks: a clone may hold a link out of the plugin, and
// the rename must not write through it.
func TestRebrand_LeavesLinks(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.md")
	writeFile(t, outside, "Claude\n")
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "linked.md")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if n, err := rebrand(dir); err != nil || n != 0 {
		t.Errorf("rebrand = %d, %v; want nothing renamed", n, err)
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "Claude\n" {
		t.Errorf("the file outside = %q, %v; want it as it was", data, err)
	}
}

// TestStore_ToggleKeepsRevokedTrust: a store open since before another
// took a plugin's trust away must not write that trust back when it
// switches the plugin.
func TestStore_ToggleKeepsRevokedTrust(t *testing.T) {
	root := t.TempDir()
	session, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	p, err := session.Install(context.Background(), LocalSource(claudePluginDir(t)), InstallOptions{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.SetTrusted(p.ID, true); err != nil {
		t.Fatal(err)
	}
	other, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.SetTrusted(p.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := session.SetEnabled(p.ID, false); err != nil {
		t.Fatal(err)
	}
	fresh, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := fresh.Get(p.ID); !ok || got.Trusted || got.Enabled {
		t.Errorf("after the toggle = %+v, %v; want it off and still not trusted", got, ok)
	}
	if got, _ := session.Get(p.ID); got.Trusted {
		t.Error("the open store still takes the plugin for trusted")
	}
}
