package termsafe

import "testing"

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		"wörld 🌍":             "wörld 🌍",
		"a\nb\tc":             "a b c",
		"\x1b[2J\r\x7f\u009b": " [2J   ",
		"a\u202eb\u2066c":     "a b c",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestLines(t *testing.T) {
	if got, want := Lines("one\n\ttwo\r\x1b\u202e\n"), "one\n\ttwo   \n"; got != want {
		t.Errorf("Lines = %q; want %q", got, want)
	}
}

func TestEscape(t *testing.T) {
	for in, want := range map[string]string{
		"wörld 🌍 'a' \\n":              "wörld 🌍 'a' \\n",
		"ls\r\x1b[2K\n? x: ls":         `ls\r\x1b[2K` + "\n    ? x: ls",
		"a\tb\vc\u0085\u200b":          `a\tb\vc\u0085\u200b`,
		"\u3164\u2800\ufe0f\U000e0041": `\u3164\u2800\ufe0f\U000e0041`,
		"a\u202eb\u2066":               `a\u202eb\u2066`,
	} {
		if got := Escape(in); got != want {
			t.Errorf("Escape(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestLine(t *testing.T) {
	if got := Line(" a\n\x1b b ", 9); got != "a b" {
		t.Errorf("Line = %q", got)
	}
	if got := Line("wörld", 2); got != "wö…" {
		t.Errorf("Line = %q; want two runes and an ellipsis", got)
	}
}
