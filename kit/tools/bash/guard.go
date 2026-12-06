package bash

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Bash command guards refuse commands that bypass dedicated tools.

var (
	// redirectRe matches >, >> or >| and its target.
	redirectRe = regexp.MustCompile(`>(?:>|\|)?\s*(\S+)`)

	// inPlaceEditRe matches sed/perl in-place flags, short, combined or --in-place.
	inPlaceEditRe = regexp.MustCompile(`\b(sed|perl)\b[^|;&]*(?:--in-place|-[a-zA-Z0-9]*i[a-zA-Z0-9.]*)\b`)

	// teeRe matches tee, optional -a, and the first target.
	teeRe = regexp.MustCompile(`\btee\s+(?:-a\s+)?(\S+)`)

	// searchCmdRe matches a search tool starting any command segment.
	searchCmdRe = regexp.MustCompile(`(?m)(?:^|[;&|(\n])\s*\b(grep|rg|ripgrep|ag|ack|find)\b`)

	// destructiveRmRe and destructiveRmSplitRe match recursive, forced rm.
	destructiveRmRe      = regexp.MustCompile(`\brm\b\s+(?:-[a-zA-Z]*(?:rf|fr|r[a-zA-Z]+f|f[a-zA-Z]+r)[a-zA-Z]*\b|--recursive\b[^|;&]*--force\b|--force\b[^|;&]*--recursive\b)`)
	destructiveRmSplitRe = regexp.MustCompile(`\brm\b[^|;&]*\s-[a-zA-Z]*r[a-zA-Z]*\b[^|;&]*\s-[a-zA-Z]*f[a-zA-Z]*\b|\brm\b[^|;&]*\s-[a-zA-Z]*f[a-zA-Z]*\b[^|;&]*\s-[a-zA-Z]*r[a-zA-Z]*\b`)

	// destructiveGitRe matches git push/checkout/switch, `reset --hard` and forced clean.
	destructiveGitRe = regexp.MustCompile(`\bgit\s+(?:push\b|checkout\b|switch\b|reset\b[^|;&]*--hard\b|clean\b[^|;&]*(?:-[a-zA-Z]*f[a-zA-Z]*\b|--force\b))`)
)

// safeRedirectTarget reports whether target writes no project file.
func safeRedirectTarget(target string) bool {
	target = strings.Trim(target, `"'`)

	switch {
	case strings.HasPrefix(target, "&"):
		return true // fd dup: >&1, >&2
	case strings.HasPrefix(target, "/dev/"):
		return true // /dev/null, /dev/stdout, /dev/stderr, /dev/fd/N
	case strings.HasPrefix(target, "/tmp/"):
		return true // scratch space outside the project
	case strings.HasPrefix(target, "("),
		strings.HasPrefix(target, ">("):
		return true // process substitution: >(cmd)
	default:
		return false
	}
}

// firstLine returns the first line of s, whitespace trimmed.
func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return strings.TrimSpace(s)
}

// redactPreviewBytes caps the preview [redactCommandPreview] returns, in bytes.
const redactPreviewBytes = 64

// envAssignmentRe matches an inline `KEY=VALUE` shell environment assignment.
var envAssignmentRe = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)=(\S+)`)

// redactCommandPreview masks `KEY=VALUE` values and truncates command for logs.
func redactCommandPreview(command string) string {
	command = strings.TrimSpace(command)
	command = envAssignmentRe.ReplaceAllString(command, "$1=<redacted>")
	if len(command) <= redactPreviewBytes {
		return command
	}
	cut := redactPreviewBytes
	for cut > 0 && !utf8.RuneStart(command[cut]) {
		cut--
	}
	return command[:cut] + "…"
}

// GuardClass names the guard family a command tripped.
type GuardClass int

const (
	// GuardNone marks a command that passes every guard.
	GuardNone GuardClass = iota
	// GuardSearch marks a search-tool bypass (grep/rg/find/…).
	GuardSearch
	// GuardFileWrite marks a file write bypassing edit approval.
	GuardFileWrite
	// GuardDestructive marks a command destroying local or remote state.
	GuardDestructive
)

// Reason returns a short label for an approval prompt.
func (c GuardClass) Reason() string {
	switch c {
	case GuardFileWrite:
		return "writes project files outside the edit flow"
	case GuardDestructive:
		return "destructive command"
	default:
		return ""
	}
}

// Classify returns the first guard class command trips.
func Classify(command string) (GuardClass, string) {
	if msg := searchCommandGuard(command); msg != "" {
		return GuardSearch, msg
	}
	if msg := fileWriteGuard(command); msg != "" {
		return GuardFileWrite, msg
	}
	if msg := destructiveCommandGuard(command); msg != "" {
		return GuardDestructive, msg
	}
	return GuardNone, ""
}

// searchCommandGuard returns a message refusing code-search commands, or "".
func searchCommandGuard(command string) string {
	m := searchCmdRe.FindStringSubmatch(command)
	if m == nil {
		return ""
	}
	tool := m[1]
	return fmt.Sprintf(
		"Error: command starts with %q, which bypasses the structured search tools.\n"+
			"Use search_project for code search (returns file:line results, respects gitignore) "+
			"or glob for file-name patterns. If you must use bash for a one-off filesystem "+
			"operation, ask the developer to run it themselves.",
		tool,
	)
}

// destructiveCommandGuard returns a message refusing destructive commands, or "".
func destructiveCommandGuard(command string) string {
	if destructiveRmRe.MatchString(command) || destructiveRmSplitRe.MatchString(command) {
		return "Error: command attempts a recursive force-delete (`rm -rf` or equivalent).\n" +
			"This is destructive and the developer has not explicitly asked for it. " +
			"Ask before retrying, or limit the delete to specific files without `-rf`."
	}
	if m := destructiveGitRe.FindString(command); m != "" {
		return fmt.Sprintf(
			"Error: command attempts a destructive git operation (%q).\n"+
				"Operations that publish state (push), drop uncommitted changes (checkout/switch), "+
				"or rewrite history (reset --hard, clean -f) are blocked unless the developer "+
				"explicitly asked. Ask before retrying.",
			strings.TrimSpace(m),
		)
	}
	return ""
}

// fileWriteGuard returns a message refusing approval-bypassing writes, or "".
func fileWriteGuard(command string) string {
	// In-place editing: sed -i, perl -i
	if m := inPlaceEditRe.FindString(command); m != "" {
		return fmt.Sprintf(
			"Error: command modifies files in-place (%s), bypassing the edit approval flow.\n"+
				"Use edit_file or write_file instead.",
			strings.TrimSpace(m),
		)
	}

	// tee to a project file
	if m := teeRe.FindStringSubmatch(command); m != nil {
		if !safeRedirectTarget(m[1]) {
			return fmt.Sprintf(
				"Error: command writes to %s via tee, bypassing the edit approval flow.\n"+
					"Use edit_file or write_file instead.",
				m[1],
			)
		}
	}

	// Output redirects to non-safe targets
	for _, m := range redirectRe.FindAllStringSubmatch(command, -1) {
		target := m[1]
		if !safeRedirectTarget(target) {
			return fmt.Sprintf(
				"Error: command writes to %s via shell redirect, bypassing the edit approval flow.\n"+
					"Use edit_file or write_file instead.\n"+
					"If you need a scratch file, redirect to /tmp/ instead.",
				target,
			)
		}
	}

	return ""
}
