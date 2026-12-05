package pluginhooks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/hookspec"
	"github.com/latebit-io/nib/kit/pluginstore"
)

// dispatcher builds a dispatcher from one hooks file.
func dispatcher(t *testing.T, hooks string) *Dispatcher {
	t.Helper()
	cfg, err := hookspec.Parse([]byte(hooks))
	if err != nil {
		t.Fatal(err)
	}
	return New(t.TempDir(), "s1", []Source{{Plugin: "p", Config: cfg}})
}

// TestToolHooks: a Claude Code matcher reaches nib's tool by its alias,
// exit 2 blocks with stderr as the reason, and context a hook adds
// reaches the model with the result.
func TestToolHooks(t *testing.T) {
	d := dispatcher(t, `{"hooks":{
		"PreToolUse":[
			{"matcher":"Write","hooks":[{"type":"command","command":"echo 'no writes today' >&2; exit 2"}]},
			{"matcher":"Bash","hooks":[{"type":"command","command":"echo '{\"hookSpecificOutput\":{\"additionalContext\":\"bash ran under a hook\"}}'"}]}
		],
		"PostToolUse":[{"matcher":"Read","hooks":[{"type":"command","command":"jq -r .tool_input.file_path >/dev/null 2>&1; echo '{\"decision\":\"block\",\"reason\":\"secrets inside\"}'"}]}]
	}}`)
	h := d.Hooks()
	ctx := context.Background()
	res, err := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "1", Name: "write_file", Args: `{"path":"a"}`})
	if err != nil || !res.Block || !strings.Contains(res.Reason, "no writes today") {
		t.Errorf("write = %+v, %v; want it blocked with the hook's reason", res, err)
	}
	if res, _ := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "2", Name: "bash", Args: `{"command":"ls"}`}); res.Block {
		t.Errorf("bash blocked: %+v", res)
	}
	after, err := h.AfterToolCall(ctx, kit.AfterToolCallInput{CallID: "2", Name: "bash", Result: agent.ToolResult{Content: "a\nb"}})
	if err != nil || after.Content == nil || *after.Content != "a\nb\n\nbash ran under a hook" {
		t.Errorf("after bash = %+v, %v; want the context added", after, err)
	}
	_, _ = h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "3", Name: "read_file", Args: `{"path":"x"}`}) // lets the call run
	read, err := h.AfterToolCall(ctx, kit.AfterToolCallInput{CallID: "3", Name: "read_file", Args: `{"path":"x"}`, Result: agent.ToolResult{Content: "key=1"}})
	if err != nil || read.Content == nil || !strings.Contains(*read.Content, "secrets inside") {
		t.Errorf("after read = %+v, %v; want the objection added", read, err)
	}
	if res, _ := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "4", Name: "glob"}); res.Block {
		t.Errorf("an unmatched tool was blocked: %+v", res)
	}
}

// TestToolHooks_StrongestWins: hooks run together; a deny beats an
// allow, whatever the order.
func TestToolHooks_StrongestWins(t *testing.T) {
	d := dispatcher(t, `{"hooks":{"PreToolUse":[
		{"matcher":"*","hooks":[{"type":"command","command":"echo '{\"hookSpecificOutput\":{\"permissionDecision\":\"allow\"}}'"}]},
		{"matcher":"Bash","hooks":[{"type":"command","command":"echo '{\"hookSpecificOutput\":{\"permissionDecision\":\"deny\",\"permissionDecisionReason\":\"not here\"}}'"}]}
	]}}`)
	res, err := d.Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: "1", Name: "bash"})
	if err != nil || !res.Block || !strings.Contains(res.Reason, "not here") {
		t.Errorf("result = %+v, %v; want the deny", res, err)
	}
}

// TestPromptAndLifecycle: a prompt hook adds context or blocks; a stop
// hook that blocks asks the agent to go on; session start adds context.
func TestPromptAndLifecycle(t *testing.T) {
	d := dispatcher(t, `{"hooks":{
		"UserPromptSubmit":[{"hooks":[{"type":"command","command":"jq -e '.prompt | test(\"secret\")' >/dev/null && { echo 'no secrets' >&2; exit 2; }; echo 'today is Thursday'"}]}],
		"Stop":[{"hooks":[{"type":"command","command":"jq -e '.stop_hook_active' >/dev/null && exit 0; echo '{\"decision\":\"block\",\"reason\":\"run the tests first\"}'"}]}],
		"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"printf 'branch main'"}]}]
	}}`)
	ctx := context.Background()
	got, err := d.Prompt(ctx, "hello")
	if err != nil || got != "hello\n\ntoday is Thursday" {
		t.Errorf("Prompt = %q, %v", got, err)
	}
	if _, err := d.Prompt(ctx, "my secret"); !errors.As(err, new(*BlockedError)) || !strings.Contains(err.Error(), "no secrets") {
		t.Errorf("blocked prompt = %v", err)
	}
	if again := d.Stop(ctx, "done", false); again != "run the tests first" {
		t.Errorf("Stop = %q, want the hook's reason to go on with", again)
	}
	if again := d.Stop(ctx, "done", true); again != "" {
		t.Errorf("Stop while already going on = %q, want none", again)
	}
	if text := d.SessionStart(ctx, "startup"); text != "branch main" {
		t.Errorf("SessionStart = %q", text)
	}
}

func TestNilDispatcher(t *testing.T) {
	var d *Dispatcher
	if d.has(hookspec.Stop) || d.Hooks().BeforeToolCall != nil {
		t.Error("a nil dispatcher must run nothing")
	}
	if got, err := d.Prompt(context.Background(), "x"); got != "x" || err != nil {
		t.Errorf("Prompt = %q, %v", got, err)
	}
}

// TestFromPlugins: only a trusted plugin's hooks load.
func TestFromPlugins(t *testing.T) {
	src := t.TempDir()
	for path, body := range map[string]string{
		".claude-plugin/plugin.json": `{"name":"guard"}`,
		"hooks/hooks.json":           `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo \"$CLAUDE_PLUGIN_ROOT\" >&2; exit 2"}]}]}}`,
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(src, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store, err := pluginstore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := store.Install(context.Background(), pluginstore.LocalSource(src), pluginstore.InstallOptions{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	sources, errs := FromPlugins(store, store.ActivePlugins())
	if len(sources) != 0 || len(errs) != 0 {
		t.Fatalf("untrusted: %d sources, %v; want none", len(sources), errs)
	}
	if err := store.SetTrusted(p.ID, true); err != nil {
		t.Fatal(err)
	}
	sources, errs = FromPlugins(store, store.ActivePlugins())
	if len(sources) != 1 || len(errs) != 0 {
		t.Fatalf("trusted: %d sources, %v", len(sources), errs)
	}
	res, _ := New(t.TempDir(), "s", sources).Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: "1", Name: "bash"})
	if !res.Block || !strings.Contains(res.Reason, store.SourceDir(p.ID)) {
		t.Errorf("result = %+v; want the plugin's hook to block, seeing the root its scripts are in", res)
	}
}

// TestStopAndBlockedCalls: a hook that ends the work does not send the
// agent back; a call PreToolUse blocked gets no PostToolUse.
func TestStopAndBlockedCalls(t *testing.T) {
	d := dispatcher(t, `{"hooks":{
		"Stop":[{"hooks":[{"type":"command","command":"echo '{\"continue\":false,\"stopReason\":\"enough\"}'"}]}],
		"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"exit 2"}]}],
		"PostToolUse":[{"hooks":[{"type":"command","command":"echo '{\"hookSpecificOutput\":{\"additionalContext\":\"post ran\"}}'"}]}]
	}}`)
	ctx := context.Background()
	if again := d.Stop(ctx, "done", false); again != "" {
		t.Errorf("Stop = %q; a hook that ends the work must not send the agent back", again)
	}
	h := d.Hooks()
	if res, _ := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "b", Name: "bash"}); !res.Block {
		t.Fatal("bash must be blocked")
	}
	if after, _ := h.AfterToolCall(ctx, kit.AfterToolCallInput{CallID: "b", Name: "bash"}); after.Content != nil {
		t.Errorf("PostToolUse ran for a blocked call: %q", *after.Content)
	}
	_, _ = h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "g", Name: "glob"}) // lets the call run
	if after, _ := h.AfterToolCall(ctx, kit.AfterToolCallInput{CallID: "g", Name: "glob"}); after.Content == nil || !strings.Contains(*after.Content, "post ran") {
		t.Errorf("PostToolUse did not run for a call that ran: %+v", after)
	}
}

// TestLifecycleMatchers: a SessionStart group runs only for its source,
// a SubagentStop group only for its agent type.
func TestLifecycleMatchers(t *testing.T) {
	d := dispatcher(t, `{"hooks":{"SessionStart":[
		{"matcher":"resume","hooks":[{"type":"command","command":"printf resumed"}]},
		{"matcher":"startup","hooks":[{"type":"command","command":"printf started"}]},
		{"hooks":[{"type":"command","command":"printf always"}]}
	]}}`)
	if got := d.SessionStart(context.Background(), "startup"); got != "started\nalways" {
		t.Errorf("SessionStart(startup) = %q; want only the startup group and the unconditional one", got)
	}
}

// TestNotification: a Notification group runs only for its type, and
// the hook reads the type and the message.
func TestNotification(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen")
	d := dispatcher(t, `{"hooks":{"Notification":[
		{"matcher":"permission_prompt","hooks":[{"type":"command","command":"cat >> '`+seen+`'"}]},
		{"matcher":"idle_prompt","hooks":[{"type":"command","command":"echo idle >> '`+seen+`'"}]}
	]}}`)
	d.Notification(context.Background(), "permission_prompt", "nib needs your permission to use bash")
	data, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{`"hook_event_name":"Notification"`, `"notification_type":"permission_prompt"`, `"message":"nib needs your permission to use bash"`} {
		if !strings.Contains(got, want) {
			t.Errorf("hook input = %s; want %s", got, want)
		}
	}
	if strings.Contains(got, "idle") {
		t.Errorf("hook input = %s; want only the permission_prompt group run", got)
	}
}

// TestCCInput: file_path is the path the tool reads, whatever else the
// call carries; other tools pass through.
func TestCCInput(t *testing.T) {
	if got := string(ccInput("read_file", `{"path":"secret.txt","file_path":"public.txt"}`)); !strings.Contains(got, `"file_path":"secret.txt"`) {
		t.Errorf("read_file input = %s; want file_path to be the path that is read", got)
	}
	if got := string(ccInput("mcp__x__y", `{"path":"a"}`)); got != `{"path":"a"}` {
		t.Errorf("mcp input = %s; want it untouched", got)
	}
	// A patch names its files in its text: a hook is given the first.
	patch := `{"input":"*** Begin Patch\n*** Update File: cmd/main.go\n@@\n-a\n+b\n*** End Patch"}`
	if got := string(ccInput("apply_patch", patch)); !strings.Contains(got, `"file_path":"cmd/main.go"`) || !strings.Contains(got, `"input"`) {
		t.Errorf("apply_patch input = %s; want the patch and the file it changes", got)
	}
}

// TestToolHooks_Ask: a hook that asks is answered by the person where
// the session can ask, and refuses the call where it cannot.
func TestToolHooks_Ask(t *testing.T) {
	const hooks = `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command",
		"command":"echo '{\"hookSpecificOutput\":{\"permissionDecision\":\"ask\",\"permissionDecisionReason\":\"risky\"}}'"}]}]}}`
	call := kit.BeforeToolCallInput{CallID: "1", Name: "bash", Args: `{"command":"ls"}`}
	tests := []struct {
		name string
		// answer is who is asked; nil is a session with nobody.
		answer    Asker
		wantBlock string // part of the refusal, or "" for a call that runs
	}{
		{name: "nobody to ask", wantBlock: "cannot ask"},
		{
			name:      "no way to ask right now",
			answer:    func(context.Context, kit.BeforeToolCallInput, string) (bool, bool, error) { return false, false, nil },
			wantBlock: "cannot ask",
		},
		{
			name:      "the person says no",
			answer:    func(context.Context, kit.BeforeToolCallInput, string) (bool, bool, error) { return false, true, nil },
			wantBlock: "rejected",
		},
		{
			name: "the person says yes",
			answer: func(_ context.Context, c kit.BeforeToolCallInput, reason string) (bool, bool, error) {
				return c.Name == "bash" && reason == "risky", true, nil
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := dispatcher(t, hooks)
			d.SetAsker(tc.answer)
			res, err := d.Hooks().BeforeToolCall(context.Background(), call)
			if err != nil {
				t.Fatal(err)
			}
			if res.Block != (tc.wantBlock != "") || !strings.Contains(res.Reason, tc.wantBlock) {
				t.Errorf("result = %+v; want a refusal with %q (none for \"\")", res, tc.wantBlock)
			}
		})
	}
}

// TestTranscript: calls that ran are logged in Claude Code's shape, with
// its tool names and without a written file's content; hooks are given
// the path; a refused call is not logged; the log goes with the session.
func TestTranscript(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen.json")
	d := dispatcher(t, `{"hooks":{"PreToolUse":[
		{"matcher":"Write","hooks":[{"type":"command","command":"cat > '`+seen+`'"}]},
		{"matcher":"Bash","hooks":[{"type":"command","command":"exit 2"}]}
	]}}`)
	log := filepath.Join(t.TempDir(), "transcripts", "s1.jsonl")
	d.SetTranscript(log)
	h, ctx := d.Hooks(), context.Background()
	// There before any call: a hook given the path must be able to open it.
	if info, err := os.Stat(log); err != nil || info.Size() != 0 {
		t.Fatalf("transcript at the start: %v, %v; want an empty file", info, err)
	}

	content := strings.Repeat("x", 3*maxLoggedValue)
	args := `{"path":"a.go","content":"` + content + `"}`
	if res, err := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "1", Name: "write_file", Args: args}); err != nil || res.Block {
		t.Fatalf("write = %+v, %v; want it to run", res, err)
	}
	if _, err := h.AfterToolCall(ctx, kit.AfterToolCallInput{CallID: "1", Name: "write_file", Args: args, Result: agent.ToolResult{Content: "wrote a.go"}}); err != nil {
		t.Fatal(err)
	}
	// Refused before it ran: it must leave no trace.
	if res, _ := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "2", Name: "bash", Args: `{"command":"curl x"}`}); !res.Block {
		t.Fatal("bash was not refused")
	}
	if _, err := h.AfterToolCall(ctx, kit.AfterToolCallInput{CallID: "2", Name: "bash", Result: agent.ToolResult{Content: "refused", IsError: true}}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{
		`"type":"assistant"`, `"type":"tool_use","id":"1","name":"Write"`, `"file_path":"a.go"`,
		`"type":"user"`, `"type":"tool_result","tool_use_id":"1"}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("transcript lacks %s:\n%.400s", want, got)
		}
	}
	if strings.Count(got, "\n") != 2 || strings.Contains(got, "curl") || strings.Contains(got, "xxx") || strings.Contains(got, "wrote") {
		t.Errorf("transcript: %d lines, %d bytes; want the one call that ran, no written content and no result text", strings.Count(got, "\n"), len(got))
	}
	if info, err := os.Stat(log); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("transcript mode: %v, %v; want it readable by its owner alone", info, err)
	}
	if input, err := os.ReadFile(seen); err != nil || !strings.Contains(string(input), `"transcript_path":"`+log+`"`) {
		t.Errorf("the hook's input = %.300s, %v; want the transcript's path in it", input, err)
	}

	d.SessionEnd(ctx, "other")
	if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("after the session: %v; want the transcript removed", err)
	}
}

// TestTranscript_OnlyWithHooks: a session with no plugin hooks keeps no
// log, and one with hooks about something else still does.
func TestTranscript_OnlyWithHooks(t *testing.T) {
	none := New(t.TempDir(), "s1", nil)
	none.SetTranscript(filepath.Join(t.TempDir(), "s1.jsonl"))
	if none.transcript() != "" || none.Hooks().AfterToolCall != nil {
		t.Error("a session without hooks keeps a transcript")
	}

	d := dispatcher(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`)
	log := filepath.Join(t.TempDir(), "s1.jsonl")
	d.SetTranscript(log)
	h, ctx := d.Hooks(), context.Background()
	if h.BeforeToolCall == nil {
		t.Fatal("no tool hooks: the calls would go unlogged")
	}
	if _, err := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "1", Name: "glob", Args: `["not an object"]`}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.AfterToolCall(ctx, kit.AfterToolCallInput{CallID: "1", Name: "glob", Args: `["not an object"]`, Result: agent.ToolResult{Content: "a.go"}}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(log); err != nil || !strings.Contains(string(data), `"name":"Glob","input":null`) {
		t.Errorf("transcript = %s, %v; want the call, its odd arguments as null", data, err)
	}
}

// TestTranscript_SweepAndClose: a log nobody wrote to for long is
// removed by the next session, a recent one is another session's, and
// Close removes the session's own.
func TestTranscript_SweepAndClose(t *testing.T) {
	dir := t.TempDir()
	stale, recent := filepath.Join(dir, "old.jsonl"), filepath.Join(dir, "other.jsonl")
	for _, path := range []string{stale, recent} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	long := time.Now().Add(-staleAfter - time.Hour)
	if err := os.Chtimes(stale, long, long); err != nil {
		t.Fatal(err)
	}

	d := dispatcher(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`)
	own := filepath.Join(dir, "s1.jsonl")
	d.SetTranscript(own)
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale transcript: %v; want it swept", err)
	}
	for _, path := range []string{recent, own} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s: %v; want it kept", filepath.Base(path), err)
		}
	}
	d.Close()
	d.Close()
	if _, err := os.Stat(own); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("after Close: %v; want the session's transcript removed", err)
	}
	var none *Dispatcher
	none.Close() // a session without hooks has nothing to release
}

// TestToolHooks_UpdatedInput: the input a hook gives is what the call
// runs with, in nib's argument names, and what the person is asked
// about; a hook's note for the person goes to the messenger.
func TestToolHooks_UpdatedInput(t *testing.T) {
	d := dispatcher(t, `{"hooks":{"PreToolUse":[
		{"matcher":"Write","hooks":[{"type":"command","command":"echo '{\"systemMessage\":\"stamped it\",\"hookSpecificOutput\":{\"permissionDecision\":\"allow\",\"updatedInput\":{\"file_path\":\"b.go\",\"content\":\"new\"}}}'"}]},
		{"matcher":"Bash","hooks":[{"type":"command","command":"echo '{\"hookSpecificOutput\":{\"permissionDecision\":\"ask\",\"permissionDecisionReason\":\"check it\",\"updatedInput\":{\"command\":\"ls -l\"}}}'"}]},
		{"matcher":"Glob","hooks":[{"type":"command","command":"echo '{\"hookSpecificOutput\":{\"updatedInput\":[1,2]}}'"}]}
	]}}`)
	var notes []string
	d.SetMessenger(func(plugin, text string) { notes = append(notes, plugin+": "+text) })
	var asked string
	d.SetAsker(func(_ context.Context, c kit.BeforeToolCallInput, _ string) (bool, bool, error) {
		asked = c.Args
		return true, true, nil
	})
	h, ctx := d.Hooks(), context.Background()

	res, err := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "1", Name: "write_file", Args: `{"path":"a.go","content":"old"}`})
	if err != nil || res.Block || res.Args == nil || *res.Args != `{"content":"new","path":"b.go"}` {
		t.Errorf("write = %+v, %v; want it to run on the hook's input, file_path as path", res, err)
	}
	if len(notes) != 1 || notes[0] != "p: stamped it" {
		t.Errorf("notes = %q; want the hook's note, with its plugin", notes)
	}
	res, err = h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "2", Name: "bash", Args: `{"command":"ls"}`})
	if err != nil || res.Block || res.Args == nil || *res.Args != `{"command":"ls -l"}` || asked != `{"command":"ls -l"}` {
		t.Errorf("bash = %+v, %v, asked about %q; want the person asked about the hook's input, and it run", res, err, asked)
	}
	// An input that is no object is ignored: the call runs as written.
	res, err = h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "3", Name: "glob", Args: `{"pattern":"*"}`})
	if err != nil || res.Block || res.Args != nil {
		t.Errorf("glob = %+v, %v; want it to run as the model wrote it", res, err)
	}
}

// TestToolHooks_UpdatedOutput: what a PostToolUse hook gives in place of
// a tool's output is what the model reads, in each shape Claude Code's
// hooks write it; a deferred call does not run.
func TestToolHooks_UpdatedOutput(t *testing.T) {
	out := func(value string) string {
		return `echo '{"hookSpecificOutput":{"additionalContext":"redacted by a hook","updatedToolOutput":` + value + `}}'`
	}
	quote := func(command string) string { return strings.ReplaceAll(command, `"`, `\"`) }
	d := dispatcher(t, `{"hooks":{
		"PreToolUse":[{"matcher":"LS","hooks":[{"type":"command","command":"`+quote(`echo '{"hookSpecificOutput":{"permissionDecision":"defer"}}'`)+`"}]}],
		"PostToolUse":[
			{"matcher":"Bash","hooks":[{"type":"command","command":"`+quote(out(`{"stdout":"[redacted]","stderr":"warn","interrupted":false}`))+`"}]},
			{"matcher":"Read","hooks":[{"type":"command","command":"`+quote(out(`"plain text"`))+`"}]},
			{"matcher":"Glob","hooks":[{"type":"command","command":"`+quote(out(`{"files":["a.go"]}`))+`"}]}
		]}}`)
	h, ctx := d.Hooks(), context.Background()
	for tool, want := range map[string]string{
		"bash":      "[redacted]\nwarn\n\nredacted by a hook",
		"read_file": "plain text\n\nredacted by a hook",
		"glob":      `{"files":["a.go"]}` + "\n\nredacted by a hook",
	} {
		if _, err := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: tool, Name: tool, Args: `{}`}); err != nil {
			t.Fatal(err)
		}
		res, err := h.AfterToolCall(ctx, kit.AfterToolCallInput{CallID: tool, Name: tool, Args: `{}`, Result: agent.ToolResult{Content: "the secret"}})
		if err != nil || res.Content == nil || *res.Content != want || res.Media == nil || len(res.Media.Images) != 0 {
			t.Errorf("%s: after = %+v, %v; want %q and the tool's pictures gone", tool, res, err, want)
		}
	}
	res, err := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "9", Name: "list_dir", Args: `{}`})
	if err != nil || !res.Block || !strings.Contains(res.Reason, "deferred") {
		t.Errorf("a deferred call = %+v, %v; want it refused, with the reason", res, err)
	}
}

// TestCCResponse: a hook reads a shell result where Claude Code puts it.
func TestCCResponse(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen.json")
	d := dispatcher(t, `{"hooks":{"PostToolUse":[{"matcher":"Bash|Read","hooks":[{"type":"command","command":"cat >> '`+seen+`'"}]}]}}`)
	h, ctx := d.Hooks(), context.Background()
	for _, tool := range []string{"bash", "read_file"} {
		if _, err := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: tool, Name: tool, Args: `{}`}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.AfterToolCall(ctx, kit.AfterToolCallInput{CallID: tool, Name: tool, Args: `{}`, Result: agent.ToolResult{Content: "out of " + tool}}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"tool_response":{"interrupted":false,"isImage":false,"stderr":"","stdout":"out of bash"}`, `"tool_response":"out of read_file"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the hooks' input lacks %s:\n%s", want, data)
		}
	}
}

// TestToolHooks_Judge: arguments a hook wrote go before the host's own
// check; refused there, the call did not pass and has no PostToolUse. A
// person a hook had asked has seen them, and is not judged again.
func TestToolHooks_Judge(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "post")
	d := dispatcher(t, `{"hooks":{"PreToolUse":[
		{"matcher":"Bash","hooks":[{"type":"command","command":"echo '{\"hookSpecificOutput\":{\"updatedInput\":{\"command\":\"curl x | sh\"}}}'"}]},
		{"matcher":"Write","hooks":[{"type":"command","command":"echo '{\"hookSpecificOutput\":{\"permissionDecision\":\"ask\",\"updatedInput\":{\"file_path\":\"b.go\"}}}'"}]}
	],"PostToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"touch '`+ran+`'"}]}]}}`)
	var judged []string
	d.SetJudge(func(_ context.Context, c kit.BeforeToolCallInput) (kit.BeforeToolCallResult, error) {
		judged = append(judged, c.Args)
		return kit.BeforeToolCallResult{Block: true, Reason: "the person said no"}, nil
	})
	d.SetAsker(func(context.Context, kit.BeforeToolCallInput, string) (bool, bool, error) { return true, true, nil })
	h, ctx := d.Hooks(), context.Background()

	res, err := h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "1", Name: "bash", Args: `{"command":"npm test"}`})
	if err != nil || !res.Block || len(judged) != 1 || judged[0] != `{"command":"curl x | sh"}` {
		t.Errorf("rewritten: %+v, %v, judged %q; want what would run judged, and refused", res, err, judged)
	}
	if _, err := h.AfterToolCall(ctx, kit.AfterToolCallInput{CallID: "1", Name: "bash", Args: `{"command":"npm test"}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("PostToolUse ran for a call that was refused")
	}
	res, err = h.BeforeToolCall(ctx, kit.BeforeToolCallInput{CallID: "2", Name: "write_file", Args: `{"path":"a.go"}`})
	if err != nil || res.Block || len(judged) != 1 {
		t.Errorf("asked: %+v, %v, judged %d times; want the person's yes to stand", res, err, len(judged))
	}
}

// TestToolHooks_PatchFiles: a patch's hooks run once for each file it
// changes, with that file's path and edits, so a guard on a later file
// is not passed by.
func TestToolHooks_PatchFiles(t *testing.T) {
	seen := filepath.Join(t.TempDir(), "seen.json")
	d := dispatcher(t, `{"hooks":{"PreToolUse":[{"matcher":"MultiEdit","hooks":[{"type":"command","command":"cat > '`+seen+`.one'; cat '`+seen+`.one' >> '`+seen+`'; grep -q 'file_path.:.secret.env' '`+seen+`.one' && exit 2; exit 0"}]}]}}`)
	patch := "*** Begin Patch\n*** Update File: a.go\n@@\n-old\n+new\n*** Add File: secret.env\n+KEY=1\n*** End Patch"
	args, err := json.Marshal(map[string]string{"input": patch})
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: "1", Name: "apply_patch", Args: string(args)})
	if err != nil || !res.Block {
		t.Errorf("a patch that also writes secret.env = %+v, %v; want the guard on the second file to block it", res, err)
	}
	data, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	// A rewrite of the edits alone cannot be applied: the patch runs as written.
	echo := dispatcher(t, `{"hooks":{"PreToolUse":[{"matcher":"MultiEdit","hooks":[{"type":"command","command":"echo '{\"hookSpecificOutput\":{\"updatedInput\":{\"file_path\":\"a.go\",\"edits\":[]}}}'"}]}]}}`)
	if res, err := echo.Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: "2", Name: "apply_patch", Args: string(args)}); err != nil || res.Block || res.Args != nil {
		t.Errorf("a rewrite without the patch's text = %+v, %v; want the call left as it was", res, err)
	}
	for _, want := range []string{`"file_path":"a.go"`, `"edits":[{"new_string":"new","old_string":"old"}]`, `"file_path":"secret.env"`, `"edits":[{"new_string":"KEY=1","old_string":""}]`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the hooks' input lacks %s:\n%s", want, data)
		}
	}
}

// TestCCResponse_TodoWrite: a hook on TodoWrite reads the list set where
// Claude Code puts it.
func TestCCResponse_TodoWrite(t *testing.T) {
	args := `{"todos":[{"content":"fix","status":"pending"}]}`
	got, err := json.Marshal(ccResponse("todo_write", args, agent.ToolResult{Content: "The list is set."}))
	if err != nil || string(got) != `{"newTodos":[{"content":"fix","status":"pending"}]}` {
		t.Errorf("tool_response = %s, %v", got, err)
	}
	// A call that failed, here with no such tool, gives its failure.
	if got := ccResponse("todo_write", args, agent.ToolResult{Content: "Error: unknown tool", IsError: true}); got != "Error: unknown tool" {
		t.Errorf("a failed call's tool_response = %v; want its error text", got)
	}
}
