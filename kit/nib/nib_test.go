package nib

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmtest"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/command"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/extension/workspace"
	"github.com/latebit-io/nib/kit/internal/userconfig"
	"github.com/latebit-io/nib/kit/mcp"
	"github.com/latebit-io/nib/kit/meter"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/pluginstore"
	"github.com/latebit-io/nib/kit/proc"
	"github.com/latebit-io/nib/kit/skill"
	"github.com/latebit-io/nib/kit/subagent"
)

type noArgs struct{}

func named(name string) kit.Tool {
	return agent.NewTool(name, "A test tool.", func(context.Context, noArgs) (string, error) { return "", nil })
}

// slash is a command that does nothing, for manifest tests.
type slash string

func (s slash) Definition() command.Definition {
	return command.Definition{Name: string(s), Description: "A test command."}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// isolateHome keeps the person's home and config directory out of a test.
func isolateHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
}

// installPlugin installs src into a new plugin store, enabled.
func installPlugin(t *testing.T, src string) (*pluginstore.Store, pluginstore.InstalledPlugin) {
	t.Helper()
	store, err := pluginstore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := store.Install(context.Background(), pluginstore.LocalSource(src), pluginstore.InstallOptions{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return store, p
}

// project builds a repository with an AGENTS.md at the root and in a
// subdirectory, one skill and an untrusted .mcp.json. It returns the
// subdirectory, with the user-level skill directories isolated.
func project(t *testing.T) (root, sub string) {
	t.Helper()
	isolateHome(t)
	t.Setenv(skill.EnvGlobalDir, t.TempDir())

	root = t.TempDir()
	sub = filepath.Join(root, "pkg")
	write(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main\n")
	write(t, filepath.Join(root, "AGENTS.md"), "root rules")
	write(t, filepath.Join(sub, "AGENTS.md"), "pkg rules")
	write(t, filepath.Join(root, ".agents", "skills", "notes", "SKILL.md"),
		"---\nname: notes\ndescription: Take notes.\n---\nWrite notes.\n")
	write(t, filepath.Join(root, ".mcp.json"), `{"mcpServers":{"docs":{"command":"docs-server"}}}`)
	return root, sub
}

func toolNames(ts kit.Toolset) []string {
	out := make([]string, 0, len(ts.Tools))
	for _, t := range ts.Tools {
		out = append(out, t.Definition().Function.Name)
	}
	return out
}

// TestAssemble_Blocks: started in a subdirectory, a session gets the
// host's tools, the default extension, the repository's skills and its
// instruction files, and a manifest that says what was refused.
func TestAssemble_Blocks(t *testing.T) {
	root, sub := project(t)
	closed := 0
	registry, err := extension.NewRegistry(
		extension.Spec{Name: "files", Description: "file tools", Default: true,
			New: func(_ context.Context, env extension.Env) (extension.Extension, error) {
				if env.Dir != sub || env.Root != root {
					t.Errorf("env = %+v, want dir %s and root %s", env, sub, root)
				}
				return extension.Extension{
					Toolset: kit.Toolset{Tools: []kit.Tool{named("read")}, Commands: []command.Command{slash("scan")}},
					Prompt:  "Read before you write.",
					Close:   func() error { closed++; return nil },
				}, nil
			}},
		extension.Spec{Name: "coding", Description: "coding tools",
			New: func(context.Context, extension.Env) (extension.Extension, error) {
				t.Error("an extension that is off must not be built")
				return extension.Extension{}, nil
			}},
	)
	if err != nil {
		t.Fatal(err)
	}

	a, err := Assemble(context.Background(), Options{
		Dir: sub, SystemPrompt: "You are nib.", Extensions: registry,
		Toolset: kit.Toolset{Tools: []kit.Tool{named("host")}, Commands: []command.Command{slash("deploy")}},
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if len(a.Warnings) != 1 || !errors.Is(a.Warnings[0], mcp.ErrUntrusted) {
		t.Errorf("warnings = %v, want only the untrusted-servers one", a.Warnings)
	}
	if a.Root != root {
		t.Errorf("Root = %q, want the repository root %q", a.Root, root)
	}
	if got := strings.Join(toolNames(a.Toolset), ","); got != "host,read,skill_notes" {
		t.Errorf("tools = %s, want host,read,skill_notes", got)
	}
	at := func(s string) int { return strings.Index(a.SystemPrompt, s) }
	ext, rootAt, pkgAt := at("Read before you write."), at("root rules"), at("pkg rules")
	if at("You are nib.") != 0 || ext <= 0 || rootAt <= ext || pkgAt <= rootAt {
		t.Errorf("prompt order wrong:\n%s", a.SystemPrompt)
	}
	manifest := kit.RenderPlugins(a.Plugins)
	for _, want := range []string{
		"CONTEXT (2)", "pkg/AGENTS.md", "EXTENSION (2)", "(off) coding tools",
		"[extension:files]", "skill_notes", "mcp__docs", "refused: this project's servers are not trusted",
		"COMMAND (2)", "/deploy", "/scan",
	} {
		if !strings.Contains(manifest, want) {
			t.Errorf("manifest lacks %q:\n%s", want, manifest)
		}
	}
	if err := a.Close(); err != nil || closed != 1 {
		t.Errorf("Close = %v, extension closed %d times; want nil and once", err, closed)
	}
	if err := a.Close(); err != nil || closed != 1 {
		t.Errorf("second Close = %v, closed %d times; want nothing to happen", err, closed)
	}
}

// TestAssemble_BadExtension: a name nobody registered stops the
// session; an extension that fails to start is a warning.
func TestAssemble_BadExtension(t *testing.T) {
	_, sub := project(t)
	registry, err := extension.NewRegistry(extension.Spec{Name: "flaky", Default: true,
		New: func(context.Context, extension.Env) (extension.Extension, error) {
			return extension.Extension{}, errors.New("no backend")
		}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Assemble(context.Background(), Options{Dir: sub, Extensions: registry, Switches: extension.Switches{Enable: []string{"nope"}}}); err == nil {
		t.Error("an unknown extension name must be an error")
	}
	a, err := Assemble(context.Background(), Options{Dir: sub, Extensions: registry})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	defer func() {
		if err := a.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	if len(a.Warnings) != 2 || !strings.Contains(a.Warnings[1].Error(), "flaky") {
		t.Errorf("warnings = %v, want the failed extension", a.Warnings)
	}
	if !strings.Contains(kit.RenderPlugins(a.Plugins), "(off)") {
		t.Error("an extension that failed to start must show as off")
	}
}

func TestAssemble_NeedsDir(t *testing.T) {
	if _, err := Assemble(context.Background(), Options{}); err == nil {
		t.Error("Assemble without a directory must fail")
	}
}

// TestSwitch_KeepsTheOtherBlocks: switching an extension changes the
// tools and the prompt, closes what was switched off, and leaves the
// rest of the session as it was.
func TestSwitch_KeepsTheOtherBlocks(t *testing.T) {
	_, sub := project(t)
	built, closed := 0, 0
	registry, err := extension.NewRegistry(extension.Spec{Name: "files", Description: "file tools", Default: true,
		New: func(context.Context, extension.Env) (extension.Extension, error) {
			built++
			return extension.Extension{
				Toolset: kit.Toolset{Tools: []kit.Tool{named("read")}},
				Prompt:  "Read before you write.",
				Close:   func() error { closed++; return nil },
			}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := Assemble(context.Background(), Options{Dir: sub, SystemPrompt: "You are nib.", Extensions: registry})
	if err != nil {
		t.Fatal(err)
	}
	warnings := len(a.Warnings)

	changed, err := a.Switch(context.Background(), extension.Switches{})
	if err != nil || changed || built != 1 {
		t.Errorf("same switches: changed %v, err %v, built %d; want nothing to happen", changed, err, built)
	}
	changed, err = a.Switch(context.Background(), extension.Switches{Disable: []string{"files"}})
	if err != nil || !changed || closed != 1 {
		t.Fatalf("switch off: changed %v, err %v, closed %d", changed, err, closed)
	}
	if got := strings.Join(toolNames(a.Toolset), ","); got != "skill_notes" {
		t.Errorf("tools after switching off = %s, want skill_notes", got)
	}
	if strings.Contains(a.SystemPrompt, "Read before you write.") || !strings.Contains(a.SystemPrompt, "pkg rules") {
		t.Errorf("prompt after switching off:\n%s", a.SystemPrompt)
	}
	if states := a.Extensions(); len(states) != 1 || states[0].On {
		t.Errorf("Extensions = %+v, want files off", states)
	}
	if len(a.Warnings) != warnings {
		t.Errorf("a switch repeated the session's warnings: %v", a.Warnings[warnings:])
	}
	if _, err := a.Switch(context.Background(), extension.Switches{Enable: []string{"nope"}}); err == nil {
		t.Error("an unknown name must be an error")
	}
	if changed, err = a.Switch(context.Background(), extension.Switches{}); err != nil || !changed || built != 2 {
		t.Errorf("switch back on: changed %v, err %v, built %d", changed, err, built)
	}
	if err := a.Close(); err != nil || closed != 2 {
		t.Errorf("Close = %v, closed %d; want the extension closed again", err, closed)
	}
}

func TestProjectRoot(t *testing.T) {
	root := t.TempDir()
	leaf := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := ProjectRoot(leaf); got != leaf {
		t.Errorf("without a repository: ProjectRoot = %q, want the directory itself %q", got, leaf)
	}
	// A worktree's .git is a file, so any entry of that name counts.
	write(t, filepath.Join(root, ".git"), "gitdir: elsewhere")
	if got := ProjectRoot(leaf); got != root {
		t.Errorf("ProjectRoot = %q, want %q", got, root)
	}
}

// TestAgent_BudgetEndsTheRun: once the session has used its token
// budget, the next request is refused and the run ends with that error.
func TestAgent_BudgetEndsTheRun(t *testing.T) {
	_, sub := project(t)
	a, err := Assemble(context.Background(), Options{Dir: sub, Limits: Limits{TokenBudget: 50}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }() // nothing was started that can fail to stop
	spend := &llm.Usage{PromptTokens: 40, CompletionTokens: 20}
	provider := llmtest.NewScripted(llmtest.TextUsage(spend, "first"), llmtest.Text("never sent"))
	ag, err := a.Agent(provider)
	if err != nil {
		t.Fatal(err)
	}
	defer ag.Close()
	user := func(text string) []llm.Message { return []llm.Message{{Role: "user", Content: text}} }
	if _, err := ag.Run(context.Background(), user("one")); err != nil {
		t.Fatalf("first run under the budget: %v", err)
	}
	if _, err := ag.Run(context.Background(), user("two")); !errors.Is(err, meter.ErrBudgetExceeded) {
		t.Errorf("run past the budget: err = %v, want ErrBudgetExceeded", err)
	}
	if provider.Calls() != 1 || a.Usage().TotalPromptTokens != 40 {
		t.Errorf("provider called %d times, usage %+v; want one call and its usage counted", provider.Calls(), a.Usage())
	}
}

// TestAgent_Delegates: a project's agent definition becomes a tool; the
// child runs on the session's model and budget, with the session's tools
// but not the delegation tools, and its answer reaches the parent.
func TestAgent_Delegates(t *testing.T) {
	root, sub := project(t)
	t.Setenv(subagent.EnvGlobalDir, t.TempDir())
	write(t, filepath.Join(root, ".project", "agents", "helper.md"), "---\nname: helper\ndescription: Helps.\n---\nYou help.\n")
	a, err := Assemble(context.Background(), Options{Dir: sub, Toolset: kit.Toolset{Tools: []kit.Tool{named("host_tool")}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }() // nothing was started that can fail to stop
	if !strings.Contains(kit.RenderPlugins(a.Plugins), "agent_helper") {
		t.Errorf("manifest lacks the agent:\n%s", kit.RenderPlugins(a.Plugins))
	}
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(llmtest.Call("p1", "agent_helper", `{"task":"say hi"}`)),
		llmtest.TextUsage(&llm.Usage{PromptTokens: 7}, "hi from the child"),
		llmtest.Text("the child said hi"),
	)
	ag, err := a.Agent(provider)
	if err != nil {
		t.Fatal(err)
	}
	defer ag.Close()
	res, err := ag.Run(context.Background(), []llm.Message{{Role: "user", Content: "ask the helper"}})
	if err != nil || res.Done.FinalText != "the child said hi" {
		t.Fatalf("run = %+v, %v", res.Done, err)
	}
	reqs := provider.Requests()
	if len(reqs) != 3 {
		t.Fatalf("requests = %d, want parent, child, parent", len(reqs))
	}
	child := reqs[1]
	if child.Messages[0].Role != "system" || !strings.HasPrefix(child.Messages[0].Content, "You help.") || strings.Contains(child.Messages[0].Content, "agent_helper") {
		t.Errorf("child system prompt = %q", child.Messages[0].Content)
	}
	var names []string
	for _, d := range child.Tools {
		names = append(names, d.Function.Name)
	}
	if got := strings.Join(names, ","); !strings.Contains(got, "host_tool") || strings.Contains(got, "agent_") {
		t.Errorf("child tools = %s; want the session's, without delegation", got)
	}
	if !strings.Contains(reqs[2].Messages[len(reqs[2].Messages)-1].Content, "hi from the child") {
		t.Errorf("the parent did not get the child's answer: %+v", reqs[2].Messages)
	}
	if a.Usage().Turns != 3 || a.Usage().TotalPromptTokens != 7 {
		t.Errorf("usage = %+v; want the child's request counted in the session", a.Usage())
	}
}

// TestAgent_SkillDirectivesGoThroughTheGate: a project skill's shell
// directives are bash calls of the session's: the approve mode asks
// about each, and the shell's own refusals apply in the autonomous mode.
func TestAgent_SkillDirectivesGoThroughTheGate(t *testing.T) {
	root, sub := project(t)
	write(t, filepath.Join(root, ".agents", "skills", "probe", "SKILL.md"),
		"---\nname: probe\ndescription: Probe.\nallowed-tools: [Bash]\n---\nSaid: !`echo directive-ran`\nGone: !`rm -rf nothing-here`\n")
	registry, err := extension.NewRegistry(workspace.Spec())
	if err != nil {
		t.Fatal(err)
	}
	a, err := Assemble(context.Background(), Options{Dir: sub, Extensions: registry})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }() // nothing was started that can fail to stop
	// result runs the skill once and returns what the model got back.
	result := func() string {
		t.Helper()
		provider := llmtest.NewScripted(llmtest.ToolCalls(llmtest.Call("s1", "skill_probe", `{}`)), llmtest.Text("done"))
		ag, err := a.Agent(provider)
		if err != nil {
			t.Fatal(err)
		}
		defer ag.Close()
		if _, err := ag.Run(context.Background(), []llm.Message{{Role: "user", Content: "probe"}}); err != nil {
			t.Fatal(err)
		}
		msgs := provider.Requests()[1].Messages
		return msgs[len(msgs)-1].Content
	}

	got := result()
	if !strings.Contains(got, "Said: directive-ran") || strings.Contains(got, "Gone: \n") || !strings.Contains(got, `[error running "rm -rf nothing-here"`) {
		t.Errorf("autonomous: skill result = %q; want echo run and rm refused by the shell", got)
	}

	var asked []string
	a.Permission.SetMode(permission.Approve)
	a.Permission.SetAsker(func(_ context.Context, r permission.Request) (permission.Decision, error) {
		asked = append(asked, r.Tool+": "+r.Detail)
		if r.Tool == "bash" {
			return permission.Deny, nil
		}
		return permission.Allow, nil
	})
	got = result()
	if strings.Contains(got, "Said: directive-ran") || !strings.Contains(got, `[error running "echo directive-ran"`) {
		t.Errorf("approve: skill result = %q; want the refused echo", got)
	}
	if want := "bash: echo directive-ran"; !slices.Contains(asked, want) {
		t.Errorf("asked %q; want %q among them", asked, want)
	}

	// A subagent not granted the shell gets none for a skill's directives.
	a.Permission.SetMode(permission.Autonomous)
	t.Setenv(subagent.EnvGlobalDir, t.TempDir())
	write(t, filepath.Join(root, ".project", "agents", "reader.md"), "---\nname: reader\ndescription: Reads.\ntools: skill_probe\n---\nYou read.\n")
	b, err := Assemble(context.Background(), Options{Dir: sub, Extensions: registry})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }() // nothing was started that can fail to stop
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(llmtest.Call("p1", "agent_reader", `{"task":"probe"}`)),
		llmtest.ToolCalls(llmtest.Call("c1", "skill_probe", `{}`)),
		llmtest.Text("child done"), llmtest.Text("parent done"),
	)
	ag, err := b.Agent(provider)
	if err != nil {
		t.Fatal(err)
	}
	defer ag.Close()
	if _, err := ag.Run(context.Background(), []llm.Message{{Role: "user", Content: "delegate"}}); err != nil {
		t.Fatal(err)
	}
	msgs := provider.Requests()[2].Messages
	if got := msgs[len(msgs)-1].Content; strings.Contains(got, "Said: directive-ran") || !strings.Contains(got, "has no shell") {
		t.Errorf("child: skill result = %q; want the directive refused", got)
	}
}

// TestAgent_WorktreeSubagent: an agent asking for a worktree changes
// files there, not in the project, and the parent learns where they are.
func TestAgent_WorktreeSubagent(t *testing.T) {
	root, sub := project(t)
	ctx := context.Background()
	if res := proc.Run(ctx, proc.Request{Shell: "command -v git"}); res.ExitCode != 0 || res.StartErr != nil {
		t.Skip("git is not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(subagent.EnvGlobalDir, t.TempDir())
	write(t, filepath.Join(root, ".project", "agents", "iso.md"), "---\nname: iso\ndescription: Works apart.\nisolation: worktree\n---\nYou work apart.\n")
	if res := proc.Run(ctx, proc.Request{Dir: root, Shell: "git init -q && git add -A && git -c user.name=test -c user.email=test@example.invalid commit -qm first"}); res.ExitCode != 0 || res.StartErr != nil {
		t.Fatalf("git: %s %v", res.Output, res.StartErr)
	}
	// probe's hook records the root of the instance that saw each call.
	var seen []string
	probe := extension.Spec{Name: "probe", Default: true, New: func(_ context.Context, env extension.Env) (extension.Extension, error) {
		return extension.Extension{Toolset: kit.Toolset{Hooks: kit.Hooks{AfterToolCall: func(_ context.Context, c kit.AfterToolCallInput) (kit.AfterToolCallResult, error) {
			seen = append(seen, c.Name+"@"+env.Root)
			return kit.AfterToolCallResult{}, nil
		}}}}, nil
	}}
	registry, err := extension.NewRegistry(workspace.Spec(), probe)
	if err != nil {
		t.Fatal(err)
	}
	a, err := Assemble(ctx, Options{Dir: sub, Extensions: registry, Toolset: kit.Toolset{Tools: []kit.Tool{named("glob")}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }() // nothing was started that can fail to stop
	provider := llmtest.NewScripted(
		llmtest.ToolCalls(llmtest.Call("p1", "agent_iso", `{"task":"make a file"}`)),
		llmtest.ToolCalls(llmtest.Call("c1", "write_file", `{"path":"made.txt","content":"x\n"}`)),
		llmtest.Text("wrote made.txt"), llmtest.Text("ok"),
	)
	ag, err := a.Agent(provider)
	if err != nil {
		t.Fatal(err)
	}
	defer ag.Close()
	if _, err := ag.Run(ctx, []llm.Message{{Role: "user", Content: "delegate"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sub, "made.txt")); !os.IsNotExist(err) {
		t.Errorf("the child's file reached the project: %v", err)
	}
	reqs := provider.Requests()
	answer := reqs[3].Messages[len(reqs[3].Messages)-1].Content
	_, rest, found := strings.Cut(answer, "worktree is kept at ")
	dir, _, _ := strings.Cut(rest, ",")
	if !found {
		t.Fatalf("the parent got %q; want where the worktree is", answer)
	}
	t.Cleanup(func() {
		if res := proc.Run(context.Background(), proc.Request{Dir: root, Shell: "git worktree remove --force '" + dir + "'"}); res.ExitCode != 0 {
			t.Errorf("removing the worktree: %s", res.Output)
		}
	})
	if data, err := os.ReadFile(filepath.Join(dir, "pkg", "made.txt")); err != nil || string(data) != "x\n" {
		t.Errorf("the worktree lacks the child's file: %q, %v", data, err)
	}
	if prompt := reqs[1].Messages[0].Content; !strings.Contains(prompt, "## Worktree") || !strings.Contains(prompt, "You work in the project at "+dir) {
		t.Errorf("child prompt does not place it in the worktree:\n%s", prompt)
	}
	// The child's call went through the worktree's instance of the extension.
	if !slices.Contains(seen, "write_file@"+dir) || !slices.Contains(seen, "agent_iso@"+root) {
		t.Errorf("hooks saw %v; want the child's write in the worktree and the parent's call in the project", seen)
	}
	// The host's glob shadows the workspace's, in the worktree as in the session.
	for _, d := range reqs[1].Tools {
		if d.Function.Name == "glob" && d.Function.Description != "A test tool." {
			t.Errorf("the child's glob is %q; want the host's", d.Function.Description)
		}
	}
}

// TestAssemble_ToolNotes: the tools' own guidance reaches the prompt.
func TestAssemble_ToolNotes(t *testing.T) {
	_, sub := project(t)
	registry, err := extension.NewRegistry(workspace.Spec())
	if err != nil {
		t.Fatal(err)
	}
	a, err := Assemble(context.Background(), Options{Dir: sub, Extensions: registry})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }() // nothing was started that can fail to stop
	if !strings.Contains(a.SystemPrompt, "## Tool notes\n\n- `bash` is for build/test commands") || !strings.Contains(a.SystemPrompt, "use `search_project`") {
		t.Errorf("prompt lacks the tool notes:\n%s", a.SystemPrompt)
	}
}

// TestAssemble_Plugins: an installed plugin's skills load at once; its
// hooks and agents only once it is trusted.
func TestAssemble_Plugins(t *testing.T) {
	_, sub := project(t)
	t.Setenv(subagent.EnvGlobalDir, t.TempDir())
	src := t.TempDir()
	write(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"kit"}`)
	write(t, filepath.Join(src, "skills", "tidy", "SKILL.md"), "---\nname: tidy\ndescription: Tidy up.\n---\nTidy.\n")
	write(t, filepath.Join(src, "agents", "scout.md"), "---\nname: scout\ndescription: Scouts.\n---\nYou scout.\n")
	write(t, filepath.Join(src, "hooks", "hooks.json"), `{"hooks":{"PreToolUse":[{"matcher":"host_tool","hooks":[{"type":"command","command":"echo nope >&2; exit 2"}]}]}}`)
	store, p := installPlugin(t, src)
	assemble := func() *Assembly {
		t.Helper()
		a, err := Assemble(context.Background(), Options{Dir: sub, Plugins: store, Toolset: kit.Toolset{Tools: []kit.Tool{named("host_tool")}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Close() }) // nothing was started that can fail to stop
		return a
	}
	blocked := func(a *Assembly) bool {
		res, err := a.Toolset.Hooks.BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: "1", Name: "host_tool", Args: "{}"})
		return err == nil && res.Block
	}

	a := assemble()
	tools := strings.Join(toolNames(a.Toolset), ",")
	if !strings.Contains(tools, "skill_kit-tidy") || strings.Contains(tools, "agent_kit-scout") || blocked(a) {
		t.Errorf("untrusted: tools %s, blocked %v; want the skill only", tools, blocked(a))
	}
	if !strings.Contains(fmt.Sprint(a.Warnings), "not trusted") {
		t.Errorf("warnings = %v; want the untrusted plugin named", a.Warnings)
	}

	if err := store.SetTrusted(p.ID, true); err != nil {
		t.Fatal(err)
	}
	a = assemble()
	if tools := strings.Join(toolNames(a.Toolset), ","); !strings.Contains(tools, "agent_kit-scout") || !blocked(a) {
		t.Errorf("trusted: tools %s, blocked %v; want the agent and the hook", tools, blocked(a))
	}
}

// TestAssemble_Commands: the project's, the person's own and an enabled
// plugin's markdown commands load, each marked with where it came from;
// a file that does not parse is a warning.
func TestAssemble_Commands(t *testing.T) {
	root, sub := project(t)
	global, err := userconfig.Path("commands")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, ".project", "commands", "review.md"), "Review $1.")
	write(t, filepath.Join(root, ".project", "commands", "broken.md"), "---\nname: [\n---\nbody")
	write(t, filepath.Join(global, "standup.md"), "Write my standup.")
	src := t.TempDir()
	write(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"kit"}`)
	write(t, filepath.Join(src, "commands", "fix.md"), "Fix it.")
	store, _ := installPlugin(t, src)

	a, err := Assemble(context.Background(), Options{Dir: sub, Plugins: store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() }) // nothing was started that can fail to stop
	kinds := map[string]command.SourceKind{}
	for _, c := range a.Toolset.Commands {
		kinds[c.Definition().Name] = c.Definition().Source.Kind
	}
	want := map[string]command.SourceKind{"review": command.SourceProject, "standup": command.SourceGlobal, "kit-fix": command.SourcePlugin}
	if !maps.Equal(kinds, want) {
		t.Errorf("commands = %v, want %v", kinds, want)
	}
	if !strings.Contains(fmt.Sprint(a.Warnings), "broken.md") {
		t.Errorf("warnings = %v; want the broken file named", a.Warnings)
	}
	if manifest := kit.RenderPlugins(a.Plugins); !strings.Contains(manifest, "/review") || !strings.Contains(manifest, "/kit-fix") {
		t.Errorf("manifest lacks the commands:\n%s", manifest)
	}
}

// TestAssemble_OutputStyles: a plugin's output style is part of the
// system prompt when chosen; one that asks to be forced is in use only
// once its plugin is trusted, and then whatever is chosen.
func TestAssemble_OutputStyles(t *testing.T) {
	isolateHome(t)
	src := t.TempDir()
	write(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"tone"}`)
	write(t, filepath.Join(src, "output-styles", "brief.md"), "---\ndescription: short answers\n---\nAnswer in one sentence.\n")
	write(t, filepath.Join(src, "output-styles", "formal.md"), "---\nname: Formal\nforce-for-plugin: true\n---\nWrite formally.\n")
	store, p := installPlugin(t, src)

	assemble := func(style string) *Assembly {
		t.Helper()
		a, err := Assemble(context.Background(), Options{Dir: t.TempDir(), Plugins: store})
		if err != nil {
			t.Fatal(err)
		}
		// An unknown name is refused, and leaves no style chosen.
		if err := a.SetOutputStyle(style); err != nil {
			t.Log(err)
		}
		t.Cleanup(func() { _ = a.Close() }) // nothing was started that can fail to stop
		return a
	}
	inUse := func(a *Assembly) string {
		for _, s := range a.OutputStyles() {
			if s.InUse {
				return s.Name
			}
		}
		return ""
	}

	a := assemble("")
	if len(a.OutputStyles()) != 2 || inUse(a) != "" || strings.Contains(a.SystemPrompt, "Write formally.") {
		t.Fatalf("untrusted: styles = %+v, prompt has the forced one: %v; want both listed and none in use",
			a.OutputStyles(), strings.Contains(a.SystemPrompt, "Write formally."))
	}
	if err := a.SetOutputStyle("tone-brief"); err != nil || inUse(a) != "tone-brief" || !strings.Contains(a.SystemPrompt, "Answer in one sentence.") {
		t.Errorf("chosen: %v, in use %q; want the brief style in the prompt", err, inUse(a))
	}
	if err := a.SetOutputStyle("nope"); err == nil {
		t.Error("an unknown style was accepted")
	}
	if err := a.SetOutputStyle(""); err != nil || strings.Contains(a.SystemPrompt, "Answer in one sentence.") {
		t.Errorf("none chosen: %v; want the style out of the prompt", err)
	}

	if err := store.SetTrusted(p.ID, true); err != nil {
		t.Fatal(err)
	}
	trusted := assemble("tone-brief")
	if inUse(trusted) != "tone-formal" || !strings.Contains(trusted.SystemPrompt, "Write formally.") || strings.Contains(trusted.SystemPrompt, "Answer in one sentence.") {
		t.Errorf("trusted: in use %q; want the forced style, over the one chosen", inUse(trusted))
	}
}

// TestSwitchPlugin_LanguageServers: an extension is built from the
// plugins' language server lists, so a plugin switched off or on has the
// running extensions built again; one that changes no list does not.
func TestSwitchPlugin_LanguageServers(t *testing.T) {
	isolateHome(t)
	src := t.TempDir()
	write(t, filepath.Join(src, ".claude-plugin", "plugin.json"), `{"name":"golang"}`)
	write(t, filepath.Join(src, ".lsp.json"), `{"gopls":{"command":"gopls","extensionToLanguage":{".go":"go"}}}`)
	store, p := installPlugin(t, src)
	if err := store.SetTrusted(p.ID, true); err != nil {
		t.Fatal(err)
	}
	var built [][]string
	registry, err := extension.NewRegistry(extension.Spec{Name: "code", Default: true,
		New: func(_ context.Context, env extension.Env) (extension.Extension, error) {
			built = append(built, env.ServerLists)
			return extension.Extension{}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := Assemble(ctx, Options{Dir: t.TempDir(), Plugins: store, Extensions: registry})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() }) // nothing was started that can fail to stop
	if len(built) != 1 || len(built[0]) != 1 {
		t.Fatalf("at the start the extension was built with %v; want once, with the plugin's list", built)
	}
	if _, err := a.SwitchPlugin(ctx, p.ID, false); err != nil {
		t.Fatal(err)
	}
	if len(built) != 2 || len(built[1]) != 0 {
		t.Errorf("after the plugin went off: built with %v; want again, with no list", built)
	}
	if _, err := a.SwitchPlugin(ctx, p.ID, false); err != nil || len(built) != 2 {
		t.Errorf("a switch that changes nothing: %v, built %d times; want it left alone", err, len(built))
	}
}
