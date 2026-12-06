// Package termsafe makes server text safe to print.
package termsafe

import (
	"strings"
	"unicode"
)

// Text replaces control characters and direction overrides with spaces.
func Text(text string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || unicode.Is(unicode.Bidi_Control, c) {
			return ' '
		}
		return c
	}, text)
}

// Line is [Text], spaces collapsed, cut to limit runes.
func Line(text string, limit int) string {
	text = strings.Join(strings.Fields(Text(text)), " ")
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit]) + "…"
	}
	return text
}
