// Package frontmatter splits YAML frontmatter from a markdown body.
package frontmatter

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

const fence = "---"

// utf8BOM is stripped before fence detection.
const utf8BOM = "\xef\xbb\xbf"

// Split decodes data's frontmatter into out, returning the body.
func Split(data []byte, out any) (body string, err error) {
	text := strings.TrimPrefix(string(data), utf8BOM)

	if !strings.HasPrefix(text, fence) {
		return text, nil
	}
	// The first line must be "---", trailing whitespace allowed.
	rest := text[len(fence):]
	nl := strings.IndexByte(rest, '\n')
	if nl < 0 || strings.TrimSpace(rest[:nl]) != "" {
		return text, nil
	}
	rest = rest[nl+1:]

	// Scans line by line for the closing fence.
	pos := 0
	for {
		eol := strings.IndexByte(rest[pos:], '\n')
		lineEnd := len(rest)
		if eol >= 0 {
			lineEnd = pos + eol
		}
		if strings.TrimSpace(rest[pos:lineEnd]) == fence {
			b := ""
			if eol >= 0 {
				b = rest[lineEnd+1:]
			}
			fmText := rest[:pos]
			if strings.TrimSpace(fmText) != "" {
				if err := yaml.Unmarshal([]byte(fmText), out); err != nil {
					return "", fmt.Errorf("frontmatter: %w", err)
				}
			}
			return b, nil
		}
		if eol < 0 {
			// Without a closing fence, the whole document is body.
			return text, nil
		}
		pos = lineEnd + 1
	}
}
