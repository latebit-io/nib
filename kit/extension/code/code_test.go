package code

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/lsp"
	"github.com/latebit-io/nib/kit/tools/files"
)

// project writes files under a new root and returns a checker over it
// using servers.
func project(t *testing.T, servers []lsp.Server, contents map[string]string) (root string, c *checker) {
	t.Helper()
	root = t.TempDir()
	for name, body := range contents {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ft, err := files.New(root, root)
	if err != nil {
		t.Fatal(err)
	}
	c = &checker{files: ft, client: lsp.New(root, servers)}
	t.Cleanup(func() {
		if err := c.client.Close(); err != nil {
			t.Error(err)
		}
		if err := ft.Close(); err != nil {
			t.Error(err)
		}
	})
	return root, c
}

// TestPlace: a symbol's first occurrence on the line, a column, or the
// line's first text.
func TestPlace(t *testing.T) {
	text := "package m\n\tx := héllo(y)\n"
	for _, tc := range []struct {
		args lspArgs
		want lsp.Position
		err  bool
	}{
		{lspArgs{Line: 2, Symbol: "héllo"}, lsp.Position{Line: 1, Column: 6}, false},
		{lspArgs{Line: 2, Symbol: "y"}, lsp.Position{Line: 1, Column: 12}, false},
		{lspArgs{Line: 2, Column: 3}, lsp.Position{Line: 1, Column: 2}, false},
		{lspArgs{Line: 2}, lsp.Position{Line: 1, Column: 1}, false},
		{lspArgs{Line: 2, Symbol: "absent"}, lsp.Position{}, true},
		{lspArgs{Line: 9}, lsp.Position{}, true},
	} {
		got, err := place(text, tc.args)
		if (err != nil) != tc.err || got != tc.want {
			t.Errorf("place(%+v) = %+v, %v; want %+v", tc.args, got, err, tc.want)
		}
	}
}

// TestAfterChange_GoSyntax: with no Go server, a change that breaks a Go
// file's syntax says so; other tools and failed calls are left alone.
func TestAfterChange_GoSyntax(t *testing.T) {
	_, c := project(t, nil, map[string]string{"a.go": "package m\n\nfunc f() {\n"})
	after := func(name, args string, failed bool) string {
		t.Helper()
		res, err := c.afterChange(context.Background(), kit.AfterToolCallInput{Name: name, Args: args, Result: kit.ToolResult{Content: "done", IsError: failed}})
		if err != nil {
			t.Fatal(err)
		}
		if res.Content == nil {
			return ""
		}
		return *res.Content
	}
	got := after("edit_file", `{"path":"a.go"}`, false)
	if !strings.HasPrefix(got, "done\n\nProblems in a.go now:\n  3:12 error: expected") || !strings.Contains(got, "(go/parser)") {
		t.Errorf("after edit = %q", got)
	}
	if got := after("read_file", `{"path":"a.go"}`, false); got != "" {
		t.Errorf("after a read = %q; want nothing added", got)
	}
	if got := after("edit_file", `{"path":"a.go"}`, true); got != "" {
		t.Errorf("after a failed edit = %q; want nothing added", got)
	}
}

// TestCode_Gopls: with gopls, the tool finds a definition by the
// symbol's text, and a change that breaks the build reports it.
func TestCode_Gopls(t *testing.T) {
	if !slices.ContainsFunc(lsp.Detect(), func(s lsp.Server) bool { return s.Language == "go" }) {
		t.Skip("gopls is not installed")
	}
	root, c := project(t, lsp.Detect(), map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.22\n",
		"a.go":   "package m\n\nfunc Hello() string { return \"hi\" }\n\nfunc use() string { return Hello() }\n",
	})
	ctx := t.Context()
	got, err := c.run(ctx, lspArgs{Operation: "definition", Path: "a.go", Line: 5, Symbol: "Hello"})
	if err != nil || got != `a.go:3:6  func Hello() string { return "hi" }` {
		t.Errorf("definition = %q, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package m\n\nfunc use() string { return Hello() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := c.afterChange(ctx, kit.AfterToolCallInput{Name: "write_file", Args: `{"path":"a.go"}`, Result: kit.ToolResult{Content: "Wrote."}})
	if err != nil || res.Content == nil || !strings.Contains(*res.Content, "Problems in a.go now:") || !strings.Contains(*res.Content, "Hello") {
		t.Errorf("after the change: %v, %v; want the undefined Hello reported", res.Content, err)
	}
}

// TestChoose: a language the person configured is theirs for all its
// extensions; the detected servers of other languages stay.
func TestChoose(t *testing.T) {
	personal := []lsp.Server{{Language: "typescript", Command: "my-ts", Extensions: []string{".ts"}}}
	detected := []lsp.Server{
		{Language: "typescript", Command: "typescript-language-server", Extensions: []string{".ts", ".js"}},
		{Language: "go", Command: "gopls", Extensions: []string{".go"}},
	}
	got := choose(personal, detected)
	if len(got) != 2 || got[0].Command != "my-ts" || got[1].Command != "gopls" {
		t.Errorf("choose = %+v; want the person's TypeScript server and gopls", got)
	}
}
