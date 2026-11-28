package lsp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestClient_Gopls runs the client against gopls, when it is installed.
func TestClient_Gopls(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls is not installed")
	}
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.22\n",
		"a.go":   "package m\n\n// Hello greets.\nfunc Hello() string { return \"hi\" }\n\nfunc use() string { return Hello() }\n",
		"b.go":   "package m\n\nfunc broken() { undefinedName() }\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := New(root, Detect())
	defer func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	a, b := filepath.Join(root, "a.go"), filepath.Join(root, "b.go")
	use := Position{Line: 5, Column: strings.Index(line(files["a.go"], 5), "Hello")}

	locs, err := c.Definition(ctx, a, files["a.go"], use)
	if err != nil || len(locs) != 1 || locs[0].Path != a || locs[0].Line != 3 || locs[0].Column != 5 {
		t.Errorf("definition = %+v, %v; want a.go 3:5", locs, err)
	}
	if refs, err := c.References(ctx, a, files["a.go"], use); err != nil || len(refs) != 2 {
		t.Errorf("references = %+v, %v; want the declaration and the use", refs, err)
	}
	if h, err := c.Hover(ctx, a, files["a.go"], use); err != nil || !strings.Contains(h, "func Hello() string") {
		t.Errorf("hover = %q, %v", h, err)
	}
	syms, err := c.Symbols(ctx, a, files["a.go"])
	names := []string{}
	for _, s := range syms {
		names = append(names, s.Name)
	}
	if err != nil || !slices.Contains(names, "Hello") || !slices.Contains(names, "use") {
		t.Errorf("symbols = %v, %v", names, err)
	}
	if ws, err := c.WorkspaceSymbols(ctx, "Hello", ""); err != nil || !slices.ContainsFunc(ws, func(s Symbol) bool { return s.Name == "Hello" }) {
		t.Errorf("workspace symbols = %+v, %v", ws, err)
	}
	diags, settled, err := c.Diagnostics(ctx, b, files["b.go"], 30*time.Second)
	if err != nil || !settled || len(diags) == 0 || !strings.Contains(diags[0].Message, "undefinedName") {
		t.Errorf("diagnostics = %+v, settled %v, %v", diags, settled, err)
	}
}
