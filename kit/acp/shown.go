package acp

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/latebit-io/nib/kit/internal/termsafe"
	"github.com/latebit-io/nib/kit/permission"
)

const (
	// maxColumns bounds a question's lines; editors may cut longer ones.
	maxColumns = 60
	// longLines is the most lines shown without their count.
	longLines = 4
	// folded ends a line's part and starts the next.
	folded = "…\n↳ "
	// tab shows a tab character.
	tab = "⇥   "
)

// about returns req's whole text, the reason first; never empty.
func about(req permission.Request) []toolContent {
	var out []toolContent
	detail, preview := inFull(numbered(req.Detail)), inFull(req.Preview)
	lines := strings.Count(detail, "\n") + 1
	if req.Preview != "" {
		lines += strings.Count(preview, "\n") + 1
	}
	if lines > longLines {
		out = append(out, textContent(fmt.Sprintf("%d lines to check", lines)))
	}
	if req.Reason != "" {
		out = append(out, textContent(fenced("", inFull(req.Reason))))
	}
	out = append(out, textContent(fenced("", detail)))
	if req.Preview != "" {
		out = append(out, textContent(fenced("diff", preview)))
	}
	return out
}

// inFull spells out text's hidden characters and folds its lines.
func inFull(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = fold(spelled(line))
	}
	return strings.Join(lines, "\n")
}

// numbered numbers text's lines when there are several.
func numbered(text string) string {
	lines := strings.Split(text, "\n")
	if len(lines) == 1 {
		return text
	}
	for i, line := range lines {
		number := strconv.Itoa(i+1) + ":"
		if line != "" {
			number += " "
		}
		lines[i] = number + line
	}
	return strings.Join(lines, "\n")
}

// spelled shows line's hidden characters, no two lines alike.
func spelled(line string) string {
	// A diff's empty context line is one space.
	line, space := strings.CutSuffix(line, " ")
	if space && line == "" {
		return " "
	}
	var b strings.Builder
	before := ' '
	for i, c := range line {
		_, size := utf8.DecodeRuneInString(line[i:])
		switch {
		case c == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, "⟨byte %02X⟩", line[i]) // not UTF-8
		case c == '\t':
			b.WriteString(tab)
		case termsafe.Hidden(c), strings.ContainsRune("⟨⇥↳", c), stray(before, c):
			b.WriteString(codePoint(c))
		default:
			b.WriteRune(c)
		}
		before = c
	}
	if space {
		b.WriteString(codePoint(' '))
	}
	return b.String()
}

// codePoint names c, as in ⟨U+200B⟩.
func codePoint(c rune) string { return fmt.Sprintf("⟨U+%04X⟩", c) }

// stray reports a mark or vowel without its script's letter.
func stray(before, c rune) bool {
	hangul := c >= 0x1160 && c <= 0x11FF || c >= 0xD7B0 && c <= 0xD7FF
	if !hangul && (!unicode.Is(unicode.M, c) || unicode.Is(unicode.Inherited, c)) {
		return false
	}
	for _, script := range unicode.Scripts {
		if unicode.Is(script, c) {
			return !unicode.Is(script, before)
		}
	}
	return true
}

// fold breaks line into parts of at most maxColumns.
func fold(line string) string {
	var b strings.Builder
	column := 0
	for _, c := range line {
		width := 1
		if c > unicode.MaxASCII {
			width = 2 // the most a character takes
		}
		if column+width >= maxColumns { // one column is the mark's
			b.WriteString(folded)
			column = 2
		}
		b.WriteRune(c)
		column += width
	}
	return b.String()
}

// fenced is text in a code block it cannot close.
func fenced(language, text string) string {
	longest, run := 0, 0
	for _, c := range text {
		if c != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	fence := strings.Repeat("`", max(3, longest+1))
	return fence + language + "\n" + text + "\n" + fence
}
