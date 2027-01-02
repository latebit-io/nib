// Package termsafe makes text from elsewhere safe to print.
package termsafe

import (
	"strconv"
	"strings"
	"unicode"
)

// Text replaces control characters and direction overrides with spaces.
func Text(text string) string { return strings.Map(clean, text) }

// Lines is [Text] with tabs and newlines kept.
func Lines(text string) string {
	return strings.Map(func(c rune) rune {
		if c == '\n' || c == '\t' {
			return c
		}
		return clean(c)
	}, text)
}

// Escape shows invisible characters as Go escapes, indenting later lines.
func Escape(text string) string {
	var b strings.Builder
	for _, c := range text {
		switch {
		case c == '\n':
			b.WriteString("\n    ")
		case !Hidden(c):
			b.WriteRune(c)
		default:
			b.WriteString(strings.Trim(strconv.QuoteRuneToASCII(c), "'"))
		}
	}
	return b.String()
}

// Hidden reports whether c shows nothing or controls the terminal.
func Hidden(c rune) bool { return !unicode.IsPrint(c) || blank(c) }

// blank reports a printable character that shows nothing.
func blank(c rune) bool {
	return c == '\u2800' || c == '\U0001d159' || unicode.In(c, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// clean returns c, or a space when c is unsafe.
func clean(c rune) rune {
	if unicode.IsControl(c) || unicode.Is(unicode.Bidi_Control, c) {
		return ' '
	}
	return c
}

// Line is [Text], spaces collapsed, cut to limit runes.
func Line(text string, limit int) string {
	text = strings.Join(strings.Fields(Text(text)), " ")
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit]) + "…"
	}
	return text
}
