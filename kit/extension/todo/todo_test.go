package todo

import (
	"context"
	"testing"

	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/hookmap"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/tools/todo"
)

// TestSpec: on by default, the tool runs without a question in approve
// mode, and a hook for Claude Code's TodoWrite matches it.
func TestSpec(t *testing.T) {
	spec := Spec()
	if !spec.Default || spec.Name != Name {
		t.Errorf("Spec = %+v; want %s, on by default", spec, Name)
	}
	gate := permission.New()
	gate.SetMode(permission.Approve)
	ext, err := spec.New(context.Background(), extension.Env{Permission: gate})
	if err != nil {
		t.Fatal(err)
	}
	if len(ext.Toolset.Tools) != 1 || ext.Toolset.Tools[0].Definition().Function.Name != todo.Name {
		t.Fatalf("extension = %+v", ext)
	}
	res, err := gate.Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: "1", Name: todo.Name, Args: `{"todos":[]}`})
	if err != nil || res.Block {
		t.Errorf("in approve mode the list = %+v, %v; want it set without a question", res, err)
	}
	if got, ok := hookmap.CCName(todo.Name); !ok || got != "TodoWrite" {
		t.Errorf("Claude Code's name = %q, %v; want TodoWrite", got, ok)
	}
}
