package files

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDiff: changed lines come with a little context; a long unchanged
// run between two changes is one line, and a long change is cut.
func TestDiff(t *testing.T) {
	var before, after []string
	for i := range 20 {
		before = append(before, fmt.Sprintf("line %d", i))
	}
	after = append(after, before...)
	after[3], after[15] = "three", "fifteen"
	got := diff(strings.Join(before, "\n")+"\n", strings.Join(after, "\n")+"\n")
	want := "@@ line 2 @@\n line 1\n line 2\n-line 3\n+three\n line 4\n line 5\n…\n line 13\n line 14\n-line 15\n+fifteen\n line 16\n line 17"
	if got != want {
		t.Errorf("diff =\n%s\nwant\n%s", got, want)
	}
	if got := diff("a\n", "a\n"); got != "(no change)" {
		t.Errorf("same text: %q", got)
	}
	if got := diff("", strings.Repeat("x\n", maxDiffLines+5)); !strings.HasSuffix(got, "… 5 more lines") {
		t.Errorf("long change tail: %q", got[len(got)-30:])
	}
}

// TestPreview: an edit is previewed as the tool would make it, a write
// against the file as it is, and a failing edit says why.
func TestPreview(t *testing.T) {
	root, _ := workspace(t)
	ft, err := New(root, filepath.Join(root, "pkg"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ft.Close() }() // read-only handle; nothing to flush
	if got := ft.PreviewEdit(`{"path":"a.go","old_string":"     3\tfunc A() {}","new_string":"     3\tfunc A() int { return 1 }"}`); !strings.Contains(got, "-func A() {}\n+func A() int { return 1 }") {
		t.Errorf("edit preview = %q", got)
	}
	if got := ft.PreviewWrite(`{"path":"new.go","content":"package pkg\n"}`); got != "@@ line 1 @@\n+package pkg" {
		t.Errorf("new file preview = %q", got)
	}
	if got := ft.PreviewEdit(`{"path":"a.go","old_string":"missing","new_string":"x"}`); !strings.HasPrefix(got, "(the edit would fail: old_string was not found") {
		t.Errorf("failing edit preview = %q", got)
	}
}

// TestDiff_FinalNewline: a newline added or removed at the end shows.
func TestDiff_FinalNewline(t *testing.T) {
	if got, want := diff("a\n", "a"), "@@ line 1 @@\n-a\n+a\n\\ No newline at end of file"; got != want {
		t.Errorf("diff = %q; want %q", got, want)
	}
	if got := diff("a", "a\n"); !strings.Contains(got, "-a\n\\ No newline at end of file\n+a") {
		t.Errorf("diff = %q", got)
	}
}

// TestPreviewWrite_UnreadableFile: a file the preview cannot show is not
// presented as new: the write would replace it.
func TestPreviewWrite_UnreadableFile(t *testing.T) {
	root, _ := workspace(t)
	if err := os.WriteFile(filepath.Join(root, "pkg", "blob.bin"), []byte("a\x00b"), 0o644); err != nil {
		t.Fatal(err)
	}
	ft, err := New(root, filepath.Join(root, "pkg"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ft.Close() }() // read-only handle; nothing to flush
	if got := ft.PreviewWrite(`{"path":"blob.bin","content":"x\n"}`); !strings.HasPrefix(got, "(replaces a file that cannot be shown: ") {
		t.Errorf("preview = %q", got)
	}
}
