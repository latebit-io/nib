// Package loader builds [kit/command.PromptCommand]s from markdown files.
package loader

import (
	"regexp"
	"strconv"
	"strings"
)

// substRe matches $ARGUMENTS, $@ and $N in a template.
var substRe = regexp.MustCompile(`\$ARGUMENTS\b|\$@|\$(\d+)`)

// Substitute returns template with its argument placeholders filled in.
func Substitute(template, args string) string {
	positional := strings.Fields(args)
	return substRe.ReplaceAllStringFunc(template, func(match string) string {
		switch match {
		case "$ARGUMENTS":
			return args
		case "$@":
			return strings.Join(positional, " ")
		default:
			// $N: match[1:] is digits; Atoi's error is dropped.
			n, _ := strconv.Atoi(match[1:])
			if n >= 1 && n <= len(positional) {
				return positional[n-1]
			}
			return ""
		}
	})
}
