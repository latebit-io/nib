package files

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/latebit-io/nib/ai/llm"
)

// patchCall is apply_patch's arguments for a patch.
func patchCall(t *testing.T, patch string) map[string]any {
	t.Helper()
	return map[string]any{"input": patch}
}

// TestPatch_AllKinds: one patch adds, updates (after an anchor, with a
// blank context line and loose spacing), moves and deletes files.
func TestPatch_AllKinds(t *testing.T) {
	root, _ := workspace(t)
	ft, err := New(root, filepath.Join(root, "pkg"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ft.Close() }() // nothing buffered
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(root, "pkg", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("u.go", "package pkg\n\nfunc A() {\n\treturn\n}\n\nfunc B() {\n\treturn\n}\n")
	write("old.txt", "keep\n")
	write("gone.txt", "bye\n")
	// Built line by line: the removed line's trailing spaces are not in the file.
	patch := strings.Join([]string{
		"*** Begin Patch",
		"*** Add File: new.txt",
		"+hello",
		"*** Update File: u.go",
		"@@ func B() {",
		"-\treturn  ",
		"+\tprintln(\"b\")",
		"*** Update File: old.txt",
		"*** Move to: moved.txt",
		"@@",
		" keep",
		"+more",
		"*** Delete File: gone.txt",
		"*** End Patch",
	}, "\n")
	tool := ft.PatchTool()
	res := tool.Execute(t.Context(), toolCall(t, patchCall(t, patch)))
	if res.IsError || res.Content != "Applied: A new.txt, M u.go, R old.txt -> moved.txt, D gone.txt." {
		t.Fatalf("result = %+v", res)
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(root, "pkg", name))
		if err != nil {
			return "<" + err.Error() + ">"
		}
		return string(data)
	}
	if got := read("u.go"); !strings.Contains(got, "func A() {\n\treturn\n}") || !strings.Contains(got, "func B() {\n\tprintln(\"b\")\n}") {
		t.Errorf("u.go = %q; want only B changed", got)
	}
	if read("new.txt") != "hello\n" || read("moved.txt") != "keep\nmore\n" {
		t.Errorf("new.txt = %q, moved.txt = %q", read("new.txt"), read("moved.txt"))
	}
	for _, name := range []string{"old.txt", "gone.txt"} {
		if _, err := os.Stat(filepath.Join(root, "pkg", name)); !os.IsNotExist(err) {
			t.Errorf("%s still exists", name)
		}
	}
	if got := Changed(PatchName, mustJSON(t, patchCall(t, patch))); strings.Join(got, ",") != "new.txt,u.go,moved.txt" {
		t.Errorf("Changed = %v", got)
	}
}

// TestPatch_CheckedBeforeWriting: one bad file leaves every file alone,
// and the preview says why.
func TestPatch_CheckedBeforeWriting(t *testing.T) {
	root, _ := workspace(t)
	ft, err := New(root, filepath.Join(root, "pkg"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ft.Close() }() // nothing buffered
	patch := "*** Begin Patch\n*** Add File: first.txt\n+x\n*** Update File: a.go\n-func Missing() {}\n+func M() {}\n*** End Patch"
	args := mustJSON(t, patchCall(t, patch))
	if got := ft.PreviewPatch(args); !strings.HasPrefix(got, "(the patch would fail: chunk 1 was not found in a.go") {
		t.Errorf("preview = %q", got)
	}
	if res := ft.PatchTool().Execute(t.Context(), toolCall(t, patchCall(t, patch))); !res.IsError {
		t.Fatalf("result = %+v; want the missing lines reported", res)
	}
	if _, err := os.Stat(filepath.Join(root, "pkg", "first.txt")); !os.IsNotExist(err) {
		t.Error("a file was written although the patch failed")
	}
	for name, patch := range map[string]string{
		"no envelope":  "*** Add File: x\n+y",
		"twice":        "*** Begin Patch\n*** Update File: a.go\n@@\n-func A() {}\n+func A1() {}\n*** Update File: a.go\n@@\n-func B() {}\n+func B1() {}\n*** End Patch",
		"add existing": "*** Begin Patch\n*** Add File: a.go\n+x\n*** End Patch",
		"outside":      "*** Begin Patch\n*** Add File: ../../x\n+x\n*** End Patch",
	} {
		if res := ft.PatchTool().Execute(t.Context(), toolCall(t, patchCall(t, patch))); !res.IsError {
			t.Errorf("%s: %+v; want a refusal", name, res)
		}
	}
	if got := ft.PreviewPatch(mustJSON(t, patchCall(t, "*** Begin Patch\n*** Update File: a.go\n@@ package pkg\n-func A() {}\n+func A() int { return 1 }\n*** End Patch"))); !strings.Contains(got, "M a.go\n@@ line") || !strings.Contains(got, "+func A() int { return 1 }") {
		t.Errorf("preview = %q", got)
	}
}

// TestPatch_EndOfFile: a chunk marked as ending the file matches its last
// lines, not an earlier copy.
func TestPatch_EndOfFile(t *testing.T) {
	op := patchOp{path: "f", chunks: []chunk{{old: []string{"x"}, new: []string{"y"}, eof: true}}}
	if got, err := op.apply("x\nmid\nx\n"); err != nil || got != "x\nmid\ny\n" {
		t.Errorf("apply = %q, %v", got, err)
	}
}

// toolCall wraps arguments as a tool call.
func toolCall(t *testing.T, args map[string]any) llm.ToolCall {
	t.Helper()
	return llm.ToolCall{Function: llm.FunctionCall{Arguments: mustJSON(t, args)}}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestPatch_KeepsTheFileIndentation: a chunk written with spaces for a
// file indented with tabs is found, and its new lines take the tabs.
func TestPatch_KeepsTheFileIndentation(t *testing.T) {
	op := patchOp{path: "f.go", chunks: []chunk{{old: []string{"    return 1"}, new: []string{"    x := 2", "    return x"}}}}
	got, err := op.apply("func f() {\n\treturn 1\n}\n")
	if err != nil || got != "func f() {\n\tx := 2\n\treturn x\n}\n" {
		t.Errorf("apply = %q, %v", got, err)
	}
}
