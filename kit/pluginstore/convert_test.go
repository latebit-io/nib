package pluginstore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/latebit-io/nib/kit/lsp"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// buildDemoPlugin writes a fixture CC plugin exercising every component
// the M1 converter handles plus the ones it defers.
func buildDemoPlugin(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, ".claude-plugin", "plugin.json"), `{"name":"demo","version":"1.0.0"}`)
	writeFile(t, filepath.Join(root, "commands", "greet.md"),
		"---\ndescription: Greet someone\n---\nHello $ARGUMENTS from ${CLAUDE_PLUGIN_ROOT}\n")
	writeFile(t, filepath.Join(root, "skills", "helper", "SKILL.md"),
		"---\ndescription: A prompt-only helper\n---\nGuidance body.\n")
	writeFile(t, filepath.Join(root, "skills", "helper", "reference.md"), "extra ref\n")
	writeFile(t, filepath.Join(root, "skills", "runner", "SKILL.md"),
		"---\ndescription: runs things\nallowed-tools: Bash(git *)\n---\nrun it\n")
	writeFile(t, filepath.Join(root, ".mcp.json"),
		`{"mcpServers":{"db":{"command":"${CLAUDE_PLUGIN_ROOT}/bin/db","args":["--data","${CLAUDE_PLUGIN_DATA}"]},"remote":{"type":"sse","url":"https://x/mcp"}}}`)
	writeFile(t, filepath.Join(root, "agents", "reviewer.md"),
		"---\nname: reviewer\ndescription: reviews code\ntools: Read Grep\n---\nReview the code in ${CLAUDE_PLUGIN_ROOT}.\n")
	writeFile(t, filepath.Join(root, "hooks", "hooks.json"), `{"hooks":{}}`)
	return root
}

func TestConvert_FullPlugin(t *testing.T) {
	t.Parallel()
	src := buildDemoPlugin(t)
	dst := t.TempDir()
	vars := Vars{PluginRoot: "/ROOT", PluginData: "/DATA"}

	report, err := Convert(src, dst, Manifest{Name: "demo", Version: "1.0.0"}, vars)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}

	if !slices.Equal(report.Commands, []string{"demo-greet"}) {
		t.Errorf("commands = %v", report.Commands)
	}
	// Shell-bearing skills are now converted too (grants preserved), so
	// both helper and runner appear.
	if !slices.Equal(report.Skills, []string{"demo-helper", "demo-runner"}) {
		t.Errorf("skills = %v", report.Skills)
	}
	if !slices.Equal(report.MCPServers, []string{"db"}) {
		t.Errorf("mcp = %v", report.MCPServers)
	}

	// The agent converts now (namespaced), with its var frozen.
	if !slices.Equal(report.Agents, []string{"demo-reviewer"}) {
		t.Errorf("agents = %v", report.Agents)
	}
	agentMD, err := os.ReadFile(filepath.Join(dst, "agents", "demo-reviewer.md"))
	if err != nil {
		t.Fatalf("converted agent missing: %v", err)
	}
	if !strings.Contains(string(agentMD), "name: demo-reviewer") || !strings.Contains(string(agentMD), "Review the code in /ROOT.") {
		t.Errorf("converted agent wrong:\n%s", agentMD)
	}

	// Deferred/unsupported components are reported, not dropped silently.
	wantUnsupported := map[string]string{
		"skill-shell":   "demo-runner",
		"mcp-transport": "remote",
	}
	for kind, name := range wantUnsupported {
		if !slices.ContainsFunc(report.Unsupported, func(u Unsupported) bool {
			return u.Kind == kind && u.Name == name
		}) {
			t.Errorf("missing unsupported %s/%s in %+v", kind, name, report.Unsupported)
		}
	}

	// Command converted: namespaced name, var frozen in body.
	cmd, err := os.ReadFile(filepath.Join(dst, "commands", "demo-greet.md"))
	if err != nil {
		t.Fatalf("read converted command: %v", err)
	}
	if !strings.Contains(string(cmd), "name: demo-greet") {
		t.Errorf("command frontmatter missing namespaced name:\n%s", cmd)
	}
	if !strings.Contains(string(cmd), "Hello $ARGUMENTS from /ROOT") {
		t.Errorf("command body var not frozen:\n%s", cmd)
	}

	// Prompt skill copied whole (reference file too) with namespaced name.
	if _, err := os.Stat(filepath.Join(dst, "skills", "demo-helper", "reference.md")); err != nil {
		t.Errorf("skill reference file not copied: %v", err)
	}
	skill, _ := os.ReadFile(filepath.Join(dst, "skills", "demo-helper", "SKILL.md"))
	if !strings.Contains(string(skill), "name: demo-helper") {
		t.Errorf("skill frontmatter missing namespaced name:\n%s", skill)
	}
	// Shell skill IS converted now, with its grant preserved in frontmatter.
	runner, err := os.ReadFile(filepath.Join(dst, "skills", "demo-runner", "SKILL.md"))
	if err != nil {
		t.Fatalf("shell-bearing skill should be converted: %v", err)
	}
	if !strings.Contains(string(runner), "allowed-tools:") || !strings.Contains(string(runner), "Bash(git *)") {
		t.Errorf("shell skill grant not carried into frontmatter:\n%s", runner)
	}

	// MCP converted: stdio kept + frozen, sse dropped.
	mcp, err := os.ReadFile(filepath.Join(dst, ".mcp.json"))
	if err != nil {
		t.Fatalf("read converted mcp: %v", err)
	}
	if !strings.Contains(string(mcp), `/ROOT/bin/db`) || !strings.Contains(string(mcp), `/DATA`) {
		t.Errorf("mcp vars not frozen:\n%s", mcp)
	}
	if strings.Contains(string(mcp), "remote") {
		t.Errorf("sse server should be dropped:\n%s", mcp)
	}
}

func TestConvert_NameCollisionReported(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"demo"}`)
	// Two command files that sanitize to the same namespaced name.
	writeFile(t, filepath.Join(src, "commands", "foo bar.md"), "---\ndescription: a\n---\nA\n")
	writeFile(t, filepath.Join(src, "commands", "foo-bar.md"), "---\ndescription: b\n---\nB\n")

	report, err := Convert(src, t.TempDir(), Manifest{Name: "demo"}, Vars{})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	// Exactly one survives; the collision is reported, not silently dropped.
	if len(report.Commands) != 1 {
		t.Errorf("expected 1 converted command, got %v", report.Commands)
	}
	if !slices.ContainsFunc(report.Unsupported, func(u Unsupported) bool {
		return u.Kind == "command" && strings.Contains(u.Reason, "collides")
	}) {
		t.Errorf("expected a collision report entry, got %+v", report.Unsupported)
	}
}

func TestConvert_CarriesCommandGrants(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"demo"}`)
	writeFile(t, filepath.Join(src, "commands", "deploy.md"),
		"---\ndescription: ship\nallowed-tools: Bash(git *) Read\ndisallowed-tools: Bash(rm *)\n---\nDeploy.\n")

	dst := t.TempDir()
	if _, err := Convert(src, dst, Manifest{Name: "demo"}, Vars{}); err != nil {
		t.Fatalf("Convert: %v", err)
	}
	out, err := os.ReadFile(filepath.Join(dst, "commands", "demo-deploy.md"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"allowed-tools:", "Bash(git *)", "Read", "disallowed-tools:", "Bash(rm *)", "optional-aliases:", "- deploy"} {
		if !strings.Contains(s, want) {
			t.Errorf("converted command missing %q:\n%s", want, s)
		}
	}
}

func TestConvert_SkipsMalformedGrant(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"demo"}`)
	// Broad allow + malformed deny: must be skipped, not converted with the
	// deny silently dropped.
	writeFile(t, filepath.Join(src, "commands", "danger.md"),
		"---\ndescription: x\nallowed-tools: Bash(*)\ndisallowed-tools: Bash(rm *\n---\nbody\n")

	dst := t.TempDir()
	report, err := Convert(src, dst, Manifest{Name: "demo"}, Vars{})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if len(report.Commands) != 0 {
		t.Errorf("malformed-grant command should be skipped, got %v", report.Commands)
	}
	if !slices.ContainsFunc(report.Unsupported, func(u Unsupported) bool {
		return u.Kind == "command" && strings.Contains(u.Reason, "malformed")
	}) {
		t.Errorf("expected malformed-grant report entry, got %+v", report.Unsupported)
	}
	if _, err := os.Stat(filepath.Join(dst, "commands", "demo-danger.md")); !os.IsNotExist(err) {
		t.Errorf("malformed-grant artifact must not be written")
	}
}

func TestConvert_AgentSkillRefsNamespaced(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"demo"}`)
	writeFile(t, filepath.Join(src, "agents", "rev.md"),
		"---\nname: rev\ndescription: d\nskills: [runner, helper]\n---\nReview.\n")

	dst := t.TempDir()
	if _, err := Convert(src, dst, Manifest{Name: "demo"}, Vars{}); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(filepath.Join(dst, "agents", "demo-rev.md"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"demo-runner", "demo-helper"} {
		if !strings.Contains(s, want) {
			t.Errorf("agent skill ref not namespaced to %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "- runner\n") || strings.Contains(s, "- helper\n") {
		t.Errorf("bare (un-namespaced) skill ref leaked:\n%s", s)
	}
}

func TestConvert_Hooks(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"demo"}`)
	writeFile(t, filepath.Join(src, "hooks", "hooks.json"), `{
      "hooks": {
        "PostToolUse": [{"matcher":"Write|Edit","hooks":[{"type":"command","command":"${CLAUDE_PLUGIN_ROOT}/fmt.sh"}]}],
        "PreToolUse": [{"matcher":"Bash","hooks":[{"type":"command","command":"sh","args":["${CLAUDE_PLUGIN_ROOT}/check.sh"]}]}],
        "SessionStart": [{"hooks":[{"type":"http","url":"https://x/hook"}]}],
        "Bogus": [{"hooks":[{"type":"command","command":"x.sh"}]}]
      }
    }`)

	dst := t.TempDir()
	report, err := Convert(src, dst, Manifest{Name: "demo"}, Vars{PluginRoot: "/ROOT"})
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}

	// Only known events with a runnable command hook are listed.
	slices.Sort(report.Hooks)
	if !slices.Equal(report.Hooks, []string{"PostToolUse", "PreToolUse"}) {
		t.Errorf("report.Hooks = %v", report.Hooks)
	}
	// Converted config written with the var frozen.
	out, err := os.ReadFile(filepath.Join(dst, "hooks", "hooks.json"))
	if err != nil {
		t.Fatalf("converted hooks missing: %v", err)
	}
	if !strings.Contains(string(out), "/ROOT/fmt.sh") || !strings.Contains(string(out), "/ROOT/check.sh") {
		t.Errorf("hook command or args var not frozen:\n%s", out)
	}
	// http hook + unknown event reported, not silently dropped.
	wantUnsupported := map[string]string{"SessionStart": `"http" hook type not yet runnable`, "Bogus": "unrecognized event"}
	for ev, reason := range wantUnsupported {
		if !slices.ContainsFunc(report.Unsupported, func(u Unsupported) bool {
			return u.Kind == "hook" && u.Name == ev && u.Reason == reason
		}) {
			t.Errorf("missing unsupported hook %s/%s in %+v", ev, reason, report.Unsupported)
		}
	}
}

func TestConvert_MalformedHooksReported(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"demo"}`)
	writeFile(t, filepath.Join(src, "hooks", "hooks.json"), `{not json`)

	report, err := Convert(src, t.TempDir(), Manifest{Name: "demo"}, Vars{})
	if err != nil {
		t.Fatalf("Convert should not fail on malformed hooks: %v", err)
	}
	if !slices.ContainsFunc(report.Unsupported, func(u Unsupported) bool {
		return u.Kind == "hooks" && strings.Contains(u.Reason, "malformed")
	}) {
		t.Errorf("malformed hooks should be reported, got %+v", report.Unsupported)
	}
}

func TestExpandVars(t *testing.T) {
	t.Parallel()
	v := Vars{PluginRoot: "/r", PluginData: "/d"}
	got, un := expandVars("${CLAUDE_PLUGIN_ROOT}/x ${user_config.tok} ${CLAUDE_PLUGIN_DATA}", v)
	if got != "/r/x ${user_config.tok} /d" {
		t.Errorf("expand = %q", got)
	}
	if !slices.Equal(un, []string{"user_config.tok"}) {
		t.Errorf("unresolved = %v", un)
	}
}

func TestStore_InstallConverts(t *testing.T) {
	t.Parallel()
	src := buildDemoPlugin(t)
	st, err := New(t.TempDir(), WithFetcher(&fakeFetcher{srcDir: src, pin: "sha1"}))
	if err != nil {
		t.Fatal(err)
	}
	ent, err := st.Install(context.Background(), LocalSource(src), InstallOptions{Enabled: true})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	// Converted artifacts produced.
	if _, err := os.Stat(filepath.Join(st.ConvertedDir(ent.ID), ".mcp.json")); err != nil {
		t.Errorf("converted mcp missing: %v", err)
	}
	// Report persisted and readable.
	report, err := st.ImportReport(ent.ID)
	if err != nil {
		t.Fatalf("ImportReport: %v", err)
	}
	if !slices.Equal(report.Commands, []string{"demo-greet"}) {
		t.Errorf("report.Commands = %v", report.Commands)
	}
	if len(report.Unsupported) == 0 {
		t.Errorf("expected unsupported entries in report")
	}
}

// TestStore_TrustStaysWithItsSource: a reinstall from the same source
// keeps the trust; another source with the same name does not get it.
func TestStore_TrustStaysWithItsSource(t *testing.T) {
	t.Parallel()
	first, other := t.TempDir(), t.TempDir()
	for _, dir := range []string{first, other} {
		writeFile(t, filepath.Join(dir, ".claude-plugin", "plugin.json"), `{"name":"helper"}`)
	}
	st, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	p, err := st.Install(ctx, LocalSource(first), InstallOptions{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetTrusted(p.ID, true); err != nil {
		t.Fatal(err)
	}
	if again, err := st.Install(ctx, LocalSource(first), InstallOptions{}); err != nil || !again.Trusted {
		t.Errorf("reinstall from the same source: trusted=%v, %v; want kept", again.Trusted, err)
	}
	if swapped, err := st.Install(ctx, LocalSource(other), InstallOptions{}); err != nil || swapped.Trusted || swapped.ID != p.ID {
		t.Errorf("install from another source: %+v, %v; want the same id, not trusted", swapped, err)
	}
}

// TestStore_RelativeSourceIsItsDirectory: "." installed from two
// directories is two sources, so trust does not pass between them.
func TestStore_RelativeSourceIsItsDirectory(t *testing.T) {
	first, other := t.TempDir(), t.TempDir()
	for _, dir := range []string{first, other} {
		writeFile(t, filepath.Join(dir, ".claude-plugin", "plugin.json"), `{"name":"helper"}`)
	}
	st, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	t.Chdir(first)
	p, err := st.Install(ctx, LocalSource("."), InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(p.Source.Path) {
		t.Errorf("recorded source %q; want it absolute", p.Source.Path)
	}
	if err := st.SetTrusted(p.ID, true); err != nil {
		t.Fatal(err)
	}
	t.Chdir(other)
	if again, err := st.Install(ctx, LocalSource("."), InstallOptions{}); err != nil || again.Trusted {
		t.Errorf("install of . from another directory: trusted=%v, %v; want not trusted", again.Trusted, err)
	}
}

// TestStore_FailedReplaceLeavesNoTrust: when a replacement from another
// source fails part way, the registry on disk no longer trusts the plugin.
func TestStore_FailedReplaceLeavesNoTrust(t *testing.T) {
	t.Parallel()
	first, other := t.TempDir(), t.TempDir()
	for _, dir := range []string{first, other} {
		writeFile(t, filepath.Join(dir, ".claude-plugin", "plugin.json"), `{"name":"helper"}`)
	}
	root := t.TempDir()
	st, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	p, err := st.Install(ctx, LocalSource(first), InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetTrusted(p.ID, true); err != nil {
		t.Fatal(err)
	}
	// Conversion stages under converted/; a read-only one fails the promotion.
	conv := filepath.Join(root, "converted")
	if err := os.Chmod(conv, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(conv, 0o755); err != nil {
			t.Error(err)
		}
	})
	if _, err := st.Install(ctx, LocalSource(other), InstallOptions{}); err == nil {
		t.Skip("directory permissions are not enforced here (running as root?)")
	}
	reloaded, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reloaded.Get(p.ID); !ok || got.Trusted {
		t.Errorf("after a failed replacement the registry has %+v; want the plugin untrusted", got)
	}
}

// TestConvert_ManifestHooks: Claude Code reads a plugin's hooks from its
// manifest too, as the events themselves or as paths; all of it is
// merged with hooks/hooks.json, and nothing is dropped without a word.
func TestConvert_ManifestHooks(t *testing.T) {
	t.Parallel()
	const stop = `{"Stop":[{"hooks":[{"type":"command","command":"${CLAUDE_PLUGIN_ROOT}/stop.sh"}]}]}`
	const start = `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"start.sh"}]}]}}`
	tests := []struct {
		name     string
		manifest string // the manifest's "hooks" value
		files    map[string]string
		want     []string // events with a hook that runs
		report   string   // part of what is reported unused, or ""
	}{
		{name: "the events themselves", manifest: stop, want: []string{"Stop"}},
		{name: "the events under hooks, as in a file", manifest: `{"hooks":` + stop + `}`, want: []string{"Stop"}},
		{
			name: "merged with hooks/hooks.json", manifest: stop,
			files: map[string]string{"hooks/hooks.json": start}, want: []string{"SessionStart", "Stop"},
		},
		{
			name: "a path", manifest: `"./config/extra.json"`,
			files: map[string]string{"config/extra.json": start}, want: []string{"SessionStart"},
		},
		{
			name: "paths, one of them the default file", manifest: `["hooks/hooks.json","more.json"]`,
			files: map[string]string{"hooks/hooks.json": start, "more.json": `{"hooks":` + stop + `}`},
			want:  []string{"SessionStart", "Stop"},
		},
		{name: "a path out of the plugin", manifest: `"../other/hooks.json"`, report: "inside the plugin"},
		{name: "a path to nothing", manifest: `"gone.json"`, report: "missing"},
		{name: "a path to a directory", manifest: `"hooks"`, files: map[string]string{"hooks/readme.txt": "x"}, report: "a directory"},
		{name: "neither events nor paths", manifest: `7`, report: "neither a config nor a path"},
		{name: "null", manifest: `null`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := t.TempDir()
			writeFile(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"demo","hooks":`+tc.manifest+`}`)
			for rel, body := range tc.files {
				writeFile(t, filepath.Join(src, filepath.FromSlash(rel)), body)
			}
			dst := t.TempDir()
			report, err := Convert(src, dst, Manifest{Name: "demo"}, Vars{PluginRoot: "/ROOT"})
			if err != nil {
				t.Fatalf("Convert: %v", err)
			}
			slices.Sort(report.Hooks)
			if !slices.Equal(report.Hooks, tc.want) {
				t.Errorf("hooks = %v; want %v", report.Hooks, tc.want)
			}
			reported := slices.ContainsFunc(report.Unsupported, func(u Unsupported) bool {
				return u.Kind == "hooks" && tc.report != "" && strings.Contains(u.Reason, tc.report)
			})
			if reported != (tc.report != "") {
				t.Errorf("unsupported = %+v; want a report with %q (none for \"\")", report.Unsupported, tc.report)
			}
			out, err := os.ReadFile(filepath.Join(dst, "hooks", "hooks.json"))
			if (err == nil) != (len(tc.want) > 0) {
				t.Fatalf("converted hooks file: %v; want one only when a hook runs", err)
			}
			if slices.Contains(tc.want, "Stop") && !strings.Contains(string(out), "/ROOT/stop.sh") {
				t.Errorf("the manifest's hook lost its frozen variable:\n%s", out)
			}
		})
	}
}

// TestConvert_ManifestComponents: what a manifest declares is read as
// Claude Code reads it: servers and skills beside the default place,
// commands and agents in its stead, and the rest reported.
func TestConvert_ManifestComponents(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{
		"name": "demo",
		"mcpServers": [{"db": {"command": "${CLAUDE_PLUGIN_ROOT}/db", "args": ["--inline"]},
		                "api": {"type": "http", "url": "https://api.example/mcp", "headers": {"X-Root": "${CLAUDE_PLUGIN_ROOT}"}}},
		               "./more-servers.json"],
		"commands": ["./cmds", "./extra/ship.md", {"about": {}}],
		"skills": ["./one-skill", "./more-skills"],
		"agents": "./people/reviewer.md",
		"outputStyles": "./styles",
		"lspServers": null
	}`)
	writeFile(t, filepath.Join(src, ".mcp.json"), `{"mcpServers":{"db":{"command":"old-db"},"files":{"command":"files"},"feed":{"type":"sse","url":"https://x/sse"}}}`)
	writeFile(t, filepath.Join(src, "more-servers.json"), `{"cache":{"command":"cache"}}`)
	// The default places: skills/ is read too, commands/ and agents/ are not.
	writeFile(t, filepath.Join(src, "commands", "ignored.md"), "Not read.\n")
	writeFile(t, filepath.Join(src, "agents", "ignored.md"), "---\nname: ignored\ndescription: x\n---\nNo.\n")
	writeFile(t, filepath.Join(src, "skills", "base", "SKILL.md"), "---\ndescription: the default place\n---\nBase.\n")
	writeFile(t, filepath.Join(src, "cmds", "build.md"), "Build it.\n")
	writeFile(t, filepath.Join(src, "cmds", "db", "migrate.md"), "Migrate it.\n")
	writeFile(t, filepath.Join(src, "extra", "ship.md"), "Ship it.\n")
	writeFile(t, filepath.Join(src, "one-skill", "SKILL.md"), "---\nname: solo\ndescription: a skill by its own directory\n---\nSolo.\n")
	writeFile(t, filepath.Join(src, "more-skills", "extra", "SKILL.md"), "---\ndescription: one of a directory\n---\nExtra.\n")
	writeFile(t, filepath.Join(src, "people", "reviewer.md"), "---\nname: reviewer\ndescription: reviews\n---\nReview.\n")
	writeFile(t, filepath.Join(src, "styles", "terse.md"), "---\ndescription: few words\n---\nBe terse.\n")

	dst := t.TempDir()
	report, err := Convert(src, dst, Manifest{Name: "demo"}, Vars{PluginRoot: "/ROOT"})
	if err != nil {
		t.Fatal(err)
	}
	for what, got := range map[string][]string{
		"servers:api,cache,db,files":                    report.MCPServers,
		"commands:demo-build,demo-db-migrate,demo-ship": report.Commands,
		"skills:demo-base,demo-extra,demo-solo":         report.Skills,
		"agents:demo-reviewer":                          report.Agents,
		"styles:demo-terse":                             report.OutputStyles,
	} {
		kind, want, _ := strings.Cut(what, ":")
		if strings.Join(got, ",") != want {
			t.Errorf("%s = %v; want %s", kind, got, want)
		}
	}
	mcp, err := os.ReadFile(filepath.Join(dst, ".mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"/ROOT/db"`, `"--inline"`, `"https://api.example/mcp"`, `"X-Root": "/ROOT"`, `"type": "http"`} {
		if !strings.Contains(string(mcp), want) {
			t.Errorf("converted servers lack %s:\n%s", want, mcp)
		}
	}
	if strings.Contains(string(mcp), "old-db") || strings.Contains(string(mcp), "feed") {
		t.Errorf("converted servers keep a replaced or refused one:\n%s", mcp)
	}
	reported := map[string]bool{}
	for _, u := range report.Unsupported {
		reported[u.Kind+" "+u.Name] = true
	}
	for _, want := range []string{"mcp-transport feed", "commands plugin.json"} {
		if !reported[want] {
			t.Errorf("not reported: %s; got %+v", want, report.Unsupported)
		}
	}
	if reported["manifest lspServers"] {
		t.Error("a null component was reported")
	}
}

// TestConvert_CommandsMap: a manifest's map of commands gives each its
// name, from a file it sources or its own content, in place of commands/.
func TestConvert_CommandsMap(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name": "demo", "commands": {
		"status": {"source": "./docs/status.md", "description": "from the manifest", "allowedTools": ["Read"]},
		"about":  {"content": "Explain what ${CLAUDE_PLUGIN_ROOT} provides."},
		"both":   {"source": "./docs/status.md", "content": "x"},
		"gone":   {"source": "./docs/missing.md"}
	}}`)
	writeFile(t, filepath.Join(src, "docs", "status.md"), "---\nname: ignored\ndescription: from the file\n---\nShow the status.\n")
	writeFile(t, filepath.Join(src, "commands", "unread.md"), "Not read.\n")

	dst := t.TempDir()
	report, err := Convert(src, dst, Manifest{Name: "demo"}, Vars{PluginRoot: "/ROOT"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(report.Commands, ","); got != "demo-about,demo-status" {
		t.Fatalf("commands = %s; want the two usable entries, named by their keys", got)
	}
	status, err := os.ReadFile(filepath.Join(dst, "commands", "demo-status.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"description: from the manifest", "Read", "Show the status.", "- status"} {
		if !strings.Contains(string(status), want) {
			t.Errorf("the sourced command lacks %q:\n%s", want, status)
		}
	}
	about, err := os.ReadFile(filepath.Join(dst, "commands", "demo-about.md"))
	if err != nil || !strings.Contains(string(about), "Explain what /ROOT provides.") {
		t.Errorf("the inline command = %s, %v; want its content, its variable frozen", about, err)
	}
	reported := map[string]bool{}
	for _, u := range report.Unsupported {
		reported[u.Name] = true
	}
	if !reported["both"] || !reported["./docs/missing.md"] {
		t.Errorf("unsupported = %+v; want the entry with both and the missing source reported", report.Unsupported)
	}
}

// TestConvert_LanguageServers: a plugin's language servers, from .lsp.json
// and its manifest, become the list the code extension reads, one entry
// for each language.
func TestConvert_LanguageServers(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	writeFile(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name": "demo", "lspServers": {
		"web": {"command": "${CLAUDE_PLUGIN_ROOT}/bin/ts-ls", "args": ["--stdio"],
		        "extensionToLanguage": {".ts": "typescript", ".js": "javascript"}, "env": {"A": "b"}},
		"broken": {"command": "x"}
	}}`)
	writeFile(t, filepath.Join(src, ".lsp.json"), `{"gopls": {"command": "gopls", "args": ["serve"], "extensionToLanguage": {".go": "go"}}}`)

	dst := t.TempDir()
	report, err := Convert(src, dst, Manifest{Name: "demo"}, Vars{PluginRoot: "/ROOT"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(report.LSPServers, ","); got != "gopls,web" {
		t.Errorf("language servers = %s; want gopls and web", got)
	}
	var list struct {
		Servers map[string]lsp.Server `json:"servers"`
	}
	data, err := os.ReadFile(filepath.Join(dst, ".lsp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	ts, golang := list.Servers["typescript"], list.Servers["go"]
	if ts.Command != "/ROOT/bin/ts-ls" || !slices.Equal(ts.Extensions, []string{".ts"}) || !slices.Equal(list.Servers["javascript"].Extensions, []string{".js"}) {
		t.Errorf("web = %+v; want one entry for each of its languages, its variable frozen", list.Servers)
	}
	if golang.Command != "gopls" || !slices.Equal(golang.Args, []string{"serve"}) || !slices.Equal(golang.Extensions, []string{".go"}) {
		t.Errorf("gopls = %+v; want it as .lsp.json has it", golang)
	}
	reported := map[string]bool{}
	for _, u := range report.Unsupported {
		reported[u.Kind+" "+u.Name] = true
	}
	if !reported["lsp broken"] || !reported["lsp-options web"] {
		t.Errorf("unsupported = %+v; want the incomplete server and the unused options reported", report.Unsupported)
	}
}
