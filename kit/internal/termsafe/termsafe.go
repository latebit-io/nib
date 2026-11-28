// Package termsafe makes text from a server safe to print or to put in
// one line: control characters and direction overrides become spaces.
package termsafe

import (
	"strings"
	"unicode"
)

// Text replaces each control character (a newline, an escape sequence)
// and direction override with a space: either could forge a line.
func Text(text string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || unicode.Is(unicode.Bidi_Control, c) {
			return ' '
		}
		return c
	}, text)
}

// Line is [Text] on one line, runs of space collapsed, cut to limit
// runes: server text bound for a model, an error or a listing.
func Line(text string, limit int) string {
	text = strings.Join(strings.Fields(Text(text)), " ")
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit]) + "…"
	}
	return text
}
