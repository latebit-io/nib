package patch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/permission"
)

// TestPatch_AskedWithItsDiff: in approve mode an apply_patch call is
// asked about with the files it changes and each one's diff.
func TestPatch_AskedWithItsDiff(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gate := permission.New()
	ext, err := Spec().New(context.Background(), extension.Env{Dir: dir, Root: dir, Permission: gate})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ext.Close() }() // a directory handle only
	if name := ext.Toolset.Tools[0].Definition().Function.Name; name != "apply_patch" {
		t.Fatalf("tool = %s", name)
	}
	var asked []permission.Request
	gate.SetMode(permission.Approve)
	gate.SetAsker(func(_ context.Context, r permission.Request) (permission.Decision, error) {
		asked = append(asked, r)
		return permission.Deny, nil
	})
	args := `{"input":"*** Begin Patch\n*** Update File: a.txt\n-one\n+two\n*** End Patch"}`
	if _, err := gate.Hooks().BeforeToolCall(context.Background(), kit.BeforeToolCallInput{CallID: "1", Name: "apply_patch", Args: args}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0].Detail != "a.txt" || !strings.Contains(asked[0].Preview, "-one\n+two") {
		t.Errorf("asked %+v; want a.txt with its diff", asked)
	}
}
