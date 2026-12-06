// Package fence wraps untrusted text in an unclosable element.
package fence

import (
	"fmt"
	"html"
	"regexp"
)

// Fence is a tag and its naming attribute.
type Fence struct {
	tag, attr string
	closing   *regexp.Regexp
}

// New returns the fence for tag and attr.
func New(tag, attr string) Fence {
	// Matches a closing tag in any case and spacing.
	closing := regexp.MustCompile(`(?i)<\s*/\s*` + regexp.QuoteMeta(tag) + `\s*>`)
	return Fence{tag: tag, attr: attr, closing: closing}
}

// Wrap returns content in the element, closing tags escaped.
func (f Fence) Wrap(value, content string) string {
	content = f.closing.ReplaceAllStringFunc(content, html.EscapeString)
	return fmt.Sprintf("<%s %s=\"%s\">\n%s\n</%s>", f.tag, f.attr, html.EscapeString(value), content, f.tag)
}
