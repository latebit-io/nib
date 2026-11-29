package files

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/latebit-io/nib/agent"
)

// buffers is an editor's open files: text by absolute path, which may
// differ from the disk's.
type buffers map[string]string

func (b buffers) ReadText(_ context.Context, path string) (string, error) {
	text, ok := b[path]
	if !ok {
		return "", fmt.Errorf("no buffer: %w", fs.ErrNotExist)
	}
	return text, nil
}

func (b buffers) WriteText(_ context.Context, path, text string) error {
	b[path] = text
	return nil
}

// TestThrough_Editor: with an editor, text is read and written through
// it, so a change not yet saved is seen and the disk is left alone; what
// the tools refuse, the editor is never asked for.
func TestThrough_Editor(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	saved := filepath.Join(root, "a.txt")
	for path, body := range map[string]string{saved: "saved\n", outside: "hidden\n"} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "link.txt")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	editor := buffers{saved: "unsaved\n", outside: "hidden\n"}
	ft, err := New(root, root, Through(editor))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := ft.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	tools := map[string]agent.Tool{}
	for _, tl := range ft.Tools() {
		tools[tl.Definition().Function.Name] = tl
	}

	if got := ok(t, tools[ReadName], map[string]any{"path": "a.txt"}); !strings.Contains(got, "unsaved") {
		t.Errorf("read = %q; want the editor's text", got)
	}
	ok(t, tools[EditName], map[string]any{"path": "a.txt", "old_string": "unsaved", "new_string": "edited"})
	ok(t, tools[WriteName], map[string]any{"path": "sub/new.txt", "content": "new\n"})
	if editor[saved] != "edited\n" || editor[filepath.Join(root, "sub", "new.txt")] != "new\n" {
		t.Errorf("editor = %v; want the edit and the new file", editor)
	}
	if disk, err := os.ReadFile(saved); err != nil || string(disk) != "saved\n" {
		t.Errorf("disk = %q, %v; want it as it was", disk, err)
	}
	if got := ft.PreviewWrite(`{"path":"a.txt","content":"edited\nmore\n"}`); got != "@@ line 1 @@\n edited\n+more" {
		t.Errorf("preview = %q; want a diff against the editor's text", got)
	}
	if got := ft.PreviewWrite(`{"path":"other.txt","content":"x\n"}`); got != "@@ line 1 @@\n+x" {
		t.Errorf("preview of a file the editor does not have = %q; want it shown as new", got)
	}
	for _, path := range []string{"link.txt", outside, "../x"} {
		if res := run(t, tools[ReadName], map[string]any{"path": path}); !res.IsError || strings.Contains(res.Content, "hidden") {
			t.Errorf("read %s = %q; want it refused", path, res.Content)
		}
	}
}
