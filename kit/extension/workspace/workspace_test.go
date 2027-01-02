package workspace

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/permission"
)

// TestSpec_BuildsShellAndFileTools checks the default, tools and prompt text.
func TestSpec_BuildsShellAndFileTools(t *testing.T) {
	spec := Spec()
	if !spec.Default {
		t.Fatalf("spec = %+v, want it on by default", spec)
	}
	dir := t.TempDir()
	ext, err := spec.New(context.Background(), extension.Env{Dir: dir, Root: dir})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range ext.Toolset.Tools {
		names = append(names, tl.Definition().Function.Name)
	}
	if got := strings.Join(names, ","); got != "bash,read_file,write_file,edit_file,glob,list_dir,search_project" {
		t.Errorf("tools = %s", got)
	}
	if !strings.Contains(ext.Prompt, dir) {
		t.Errorf("prompt does not name the project: %q", ext.Prompt)
	}
	if err := ext.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// TestPolicies checks what approve mode asks about and allows.
func TestPolicies(t *testing.T) {
	dir := t.TempDir()
	var asked []permission.Request
	answer := permission.Deny
	gate := permission.New()
	gate.SetAsker(func(_ context.Context, r permission.Request) (permission.Decision, error) {
		asked = append(asked, r)
		return answer, nil
	})
	ext, err := Spec().New(context.Background(), extension.Env{Dir: dir, Root: dir, Permission: gate})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ext.Close() }() // close error dropped
	shell := ext.Toolset.Tools[0]
	// run gates a call and, if passed, runs it.
	run := func(id, command string) (blocked bool, output agent.ToolResult) {
		t.Helper()
		args := `{"command":"` + command + `"}`
		res, err := gate.Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: id, Name: "bash", Args: args})
		if err != nil {
			t.Fatal(err)
		}
		if res.Block {
			return true, agent.ToolResult{}
		}
		return false, shell.Execute(context.Background(), llm.ToolCall{ID: id, Function: llm.FunctionCall{Name: "bash", Arguments: args}})
	}

	if blocked, out := run("1", "rm -rf build"); blocked || !out.IsError {
		t.Errorf("autonomous: the gate must pass the call and the shell itself must refuse it: blocked %v, %+v", blocked, out)
	}
	if len(asked) != 0 {
		t.Fatalf("the autonomous mode asked %d times", len(asked))
	}

	gate.SetMode(permission.Approve)
	if blocked, _ := run("2", "rm -rf build"); !blocked {
		t.Error("a denied command must not reach the shell")
	}
	answer = permission.Allow
	if blocked, out := run("3", "rm -rf build"); blocked || out.IsError {
		t.Errorf("an approved risky command must run: blocked %v, %+v", blocked, out)
	}
	if asked[0].Detail != "rm -rf build" || asked[0].Reason == "" {
		t.Errorf("request = %+v, want the command and why it is risky", asked[0])
	}
	if run("4", `\n  rm -rf build\\ \n`); asked[len(asked)-1].Detail != `rm -rf build\ ` {
		t.Errorf("request = %+v, want the escaped space kept", asked[len(asked)-1])
	}
	// Unicode spaces are part of the command's first word.
	for i, space := range []string{"\\u000b", "\\u0085", "\\u00a0", "\\u2003"} {
		before := len(asked)
		if run(fmt.Sprint("s", i), space+"grep x; echo y"); len(asked) != before+1 {
			t.Errorf("a command after %s ran without a question", space)
		}
	}
	before := len(asked)
	if blocked, _ := run("5", ` \t\n`); blocked || len(asked) != before {
		t.Errorf("a blank command was asked about")
	}
	for tool, args := range map[string]string{"read_file": `{"path":"a"}`, "glob": `{"pattern":"*"}`, "bash": `{"command":"grep -r x ."}`} {
		res, err := gate.Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: tool, Name: tool, Args: args})
		if err != nil || res.Block {
			t.Errorf("%s: %+v, %v; want it to pass", tool, res, err)
		}
	}
	if len(asked) != before {
		t.Errorf("reads and search commands were asked about %d times", len(asked)-before)
	}
	res, err := gate.Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: "w", Name: "write_file", Args: `{"path":"a.go","content":"package a\n"}`})
	if last := asked[len(asked)-1]; err != nil || res.Block || last.Detail != "a.go" || !strings.Contains(last.Preview, "+package a") {
		t.Errorf("write_file: %+v, %v, last request %+v; want it asked about with its path and the change", res, err, last)
	}
}

// TestShell_WithoutAGateStillRefuses checks a gateless shell refuses a risky command.
func TestShell_WithoutAGateStillRefuses(t *testing.T) {
	dir := t.TempDir()
	ext, err := Spec().New(context.Background(), extension.Env{Dir: dir, Root: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ext.Close() }() // close error dropped
	out := ext.Toolset.Tools[0].Execute(context.Background(), llm.ToolCall{ID: "1", Function: llm.FunctionCall{Arguments: `{"command":"rm -rf build"}`}})
	if !out.IsError {
		t.Errorf("result = %+v, want the shell's refusal", out)
	}
}
