package command

import "strings"

// parseSlash returns a slash command's lowercase name and arguments.
func parseSlash(input string) (name, args string, ok bool) {
	if len(input) < 2 || input[0] != '/' {
		return "", "", false
	}
	rest := input[1:]
	if strings.ContainsAny(rest, "\n\r") {
		return "", "", false
	}

	sp := strings.IndexByte(rest, ' ')
	if sp < 0 {
		name = rest
	} else {
		name = rest[:sp]
		args = strings.TrimLeft(rest[sp:], " ")
	}

	if !ValidName(name) {
		return "", "", false
	}
	return strings.ToLower(name), args, true
}

// ValidName reports whether s matches [a-zA-Z0-9_-]+.
func ValidName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9':
		case c == '_' || c == '-':
		default:
			return false
		}
	}
	return true
}
