package files

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/latebit-io/nib/kit/tools/search"
)

// TestGitignore: glob and search leave out what the repository's
// .gitignore files do, a nearer file and a later line deciding; a
// directory asked for by name is still searched.
func TestGitignore(t *testing.T) {
	root, tools := workspace(t)
	for name, body := range map[string]string{
		".gitignore":         "build/\n*.log\n!keep.log\n/top.txt\n",
		".git/info/exclude":  "secret.go\n",
		"top.txt":            "needle\n",
		"pkg/.gitignore":     "gen/**\n!deep/again.log\n",
		"pkg/build/x.go":     "needle\n",
		"pkg/a.log":          "needle\n",
		"pkg/keep.log":       "needle\n",
		"pkg/top.txt":        "needle\n",
		"pkg/gen/y.go":       "needle\n",
		"pkg/deep/again.log": "needle\n",
		"pkg/secret.go":      "needle\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := "deep/again.log\nkeep.log\ntop.txt"
	var got []string
	for _, p := range []string{"**/*.log", "**/*.txt", "**/*.go"} {
		got = append(got, strings.Split(ok(t, tools["glob"], map[string]any{"pattern": p}), "\n")...)
	}
	if strings.Join(got, "\n") != want+"\na.go\ndeep/b.go" {
		t.Errorf("glob = %q; want %q and the Go files", got, want)
	}
	if got := ok(t, tools["glob"], map[string]any{"pattern": "*.txt", "path": ".."}); got != "No files match." {
		t.Errorf("the root's top.txt is ignored from the root's file; got %q", got)
	}
	if got := ok(t, tools["glob"], map[string]any{"pattern": "*", "path": "build"}); got != "build/x.go" {
		t.Errorf("an ignored directory asked for by name = %q; want its file", got)
	}

	ft, err := New(root, filepath.Join(root, "pkg"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ft.Close() }() // read-only handle; nothing to flush
	results, err := ft.Search(context.Background(), "", "needle", search.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range results {
		paths = append(paths, r.Path)
	}
	if got := fmt.Sprint(paths); got != "[deep/again.log keep.log top.txt]" {
		t.Errorf("search found %s; want only the files no rule leaves out", got)
	}
}

// TestGlob_SaysWhenThereAreMore: past the cap the listing stops and says so.
func TestGlob_SaysWhenThereAreMore(t *testing.T) {
	root, tools := workspace(t)
	for i := range maxMatches + 7 {
		if err := os.WriteFile(filepath.Join(root, "pkg", fmt.Sprintf("f%03d.txt", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := ok(t, tools["glob"], map[string]any{"pattern": "*.txt"})
	if !strings.HasSuffix(got, fmt.Sprintf("[more exist than the %d shown; narrow the pattern or path]", maxMatches)) {
		t.Errorf("glob tail = %q", got[len(got)-80:])
	}
}
