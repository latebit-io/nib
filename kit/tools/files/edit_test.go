package files

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEdit_Forgiving: old_string copied with read_file's line numbers, or
// with other indentation, still finds its one place; anything less
// certain is refused and the file is left alone.
func TestEdit_Forgiving(t *testing.T) {
	for _, tc := range []struct {
		name, file, old, new, want string
		note                       string // in the result; "" for a refusal
	}{
		{
			name: "line numbers", file: "package pkg\n\nfunc A() {}\nfunc B() {}\n",
			old: "     3\tfunc A() {}\n     4\tfunc B() {}", new: "     3\tfunc A() int { return 1 }\n     4\tfunc B() {}",
			want: "package pkg\n\nfunc A() int { return 1 }\nfunc B() {}\n", note: "line numbers dropped",
		},
		{
			name: "numbers on old only", file: "a\nb\n", old: "     1\ta", new: "z",
			want: "z\nb\n", note: "line numbers dropped",
		},
		{
			name: "spaces for tabs", file: "func f() {\n\tif x {\n\t\treturn 1\n\t}\n}\n",
			old: "    if x {\n        return 1\n    }", new: "    if x {\n        return 2\n    }",
			want: "func f() {\n\tif x {\n\t\treturn 2\n\t}\n}\n", note: "indentation ignored",
		},
		{
			name: "deeper new line", file: "  call()\n", old: "    call()", new: "    if ok {\n      call()\n    }",
			want: "  if ok {\n    call()\n  }\n", note: "indentation ignored",
		},
		{
			name: "deeper line, spaces for tabs", file: "\t\tcall()\n", old: "  call()", new: "  if ok {\n    call()\n  }",
			want: "\t\tcall()\n",
		},
		{
			name: "numbered old, literal new", file: "a\nb\n", old: "     1\ta", new: "1\tvalue",
			want: "1\tvalue\nb\n", note: "line numbers dropped",
		},
		{name: "unpadded numbers are text", file: "x\n", old: "1\tx", new: "y", want: "x\n"},
		{name: "no blank line after the last", file: "\tfoo\n", old: "foo\n\n", new: "bar\n\n", want: "\tfoo\n"},
		{name: "loose match twice", file: "\ta()\n\ta()\n", old: "a()", new: "b()", want: "\ta()\n\ta()\n"},
		{name: "indentation two ways", file: "a\n\tb\n", old: "a\nb", new: "x\ny", want: "a\n\tb\n"},
		{name: "bare numbers are text", file: "x\n10\n11\n", old: "10\n12", new: "y", want: "x\n10\n11\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, tools := workspace(t)
			file := filepath.Join(root, "pkg", "e.txt")
			if err := os.WriteFile(file, []byte(tc.file), 0o644); err != nil {
				t.Fatal(err)
			}
			res := run(t, tools["edit_file"], map[string]any{"path": "e.txt", "old_string": tc.old, "new_string": tc.new})
			if res.IsError != (tc.note == "") || (tc.note != "" && !strings.Contains(res.Content, tc.note)) {
				t.Errorf("result = %+v; want note %q", res, tc.note)
			}
			if data, err := os.ReadFile(file); err != nil || string(data) != tc.want {
				t.Errorf("file = %q, %v; want %q", data, err, tc.want)
			}
		})
	}
}

// TestEdit_ShowsTheNearestLines: a failed edit names the lines that come
// closest, numbered as read_file numbers them.
func TestEdit_ShowsTheNearestLines(t *testing.T) {
	_, tools := workspace(t)
	res := run(t, tools["edit_file"], map[string]any{"path": "a.go", "old_string": "func A() {\n\treturn nil\n}", "new_string": "x"})
	if !res.IsError || !strings.Contains(res.Content, "nearest lines") || !strings.Contains(res.Content, "     3\tfunc A() {}\n") {
		t.Errorf("result = %+v; want the lines around func A", res)
	}
	res = run(t, tools["edit_file"], map[string]any{"path": "a.go", "old_string": "nothing like it", "new_string": "x"})
	if !res.IsError || strings.Contains(res.Content, "nearest") {
		t.Errorf("result = %+v; want a plain not-found error", res)
	}
}

// TestEdit_Caps: a loose edit that would pass the write cap by moving a
// deep indentation onto many lines is refused before it is built, and a
// failed edit's excerpt stays small around a very long line.
func TestEdit_Caps(t *testing.T) {
	root, tools := workspace(t)
	deep := strings.Repeat("\t", 200<<10) + "x\n"
	if err := os.WriteFile(filepath.Join(root, "pkg", "deep.txt"), []byte(deep), 0o644); err != nil {
		t.Fatal(err)
	}
	res := run(t, tools["edit_file"], map[string]any{"path": "deep.txt", "old_string": "  x", "new_string": strings.Repeat("  y\n", 4000)})
	if !res.IsError || !strings.Contains(res.Content, "write cap") {
		t.Errorf("result = %.200q; want the write cap", res.Content)
	}
	long := strings.Repeat("y", 100<<10) + "\nfunc A() {}\n"
	if err := os.WriteFile(filepath.Join(root, "pkg", "long.go"), []byte(long), 0o644); err != nil {
		t.Fatal(err)
	}
	res = run(t, tools["edit_file"], map[string]any{"path": "long.go", "old_string": "func A() {\n\treturn nil\n}", "new_string": "x"})
	if !res.IsError || len(res.Content) > maxRegionBytes+300 || !strings.Contains(res.Content, "…") {
		t.Errorf("excerpt is %d bytes; want it cut near %d", len(res.Content), maxRegionBytes)
	}
}
