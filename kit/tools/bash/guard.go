package bash

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Bash command guards refuse commands that bypass dedicated tools.

// Parts of a shell word, without separators or redirects.
const (
	substitution = `\$\((?:[^()|;&<>]|\([^()|;&<>]*\))*\)`
	quoted       = `"(?:` + substitution + `|\\.|[^"\\|;&<>])*"|'[^'|;&<>]*'`
	wordPart     = `(?:` + substitution + "|`[^`\\s|;&<>][^`|;&<>\n]*`|" + `[^\s|;&<>()])`
)

// word matches one shell word; an opening quote is honoured.
const word = `(?:(?:` + quoted + `)` + wordPart + `*|` + wordPart + `+)`

// formattedDate matches a date command that prints no blank.
const formattedDate = `date(?:[ \t]+-u)?[ \t]+["']?\+["']?(?:%-?[1-9]?[aAbBCdDFgGhHIjmMNpRsSTuUVwWyYzZ]|[\w:+-]|\.[\w%])*["']?`

// scratchHint tells the model which scratch files pass.
const scratchHint = "If you need a scratch file, use a plain name in /tmp/, without variables when the command has a \"..\" part."

var (
	wordRe = regexp.MustCompile(word)

	// redirectRe matches >, >>, >| or >& and its target.
	redirectRe = regexp.MustCompile(`>([>|&]?)\s*(` + word + `)`)

	// anyRedirectRe matches a whole redirect, input or output.
	anyRedirectRe = regexp.MustCompile(`(?:&|\d+)?(?:<{1,3}[&-]?|>[>|&]?)\s*` + word)

	// descriptorRe matches a descriptor and what quoted text adds.
	descriptorRe = regexp.MustCompile("^(?:\\d+-?|-)(?:\\.?[\\\\\"'}\\],]*|(\\\\[nrt][^/$`]*))$")

	// scratchRe matches the start of a target outside the project.
	scratchRe = regexp.MustCompile(`^(?:\\?["'])?/(?:dev|tmp)/`)

	// knownRe matches the process number and dates without blanks.
	knownRe = regexp.MustCompile(`\$\$|\$\(` + formattedDate + "\\)|`" + formattedDate + "`")

	// expansionRe matches any other expansion, or the start of one.
	expansionRe = regexp.MustCompile(`\$\w+|\$\{[^{}]*\}|\$\((?:[^()]|\([^()]*\))*\)|` + "`[^`]*`" + `|\{[^{}]*\}|\$`)

	// quotedRe matches a quoted part of a word.
	quotedRe = regexp.MustCompile(`"[^"]*"|'[^']*'`)

	// textRe matches the start of cat, date, echo or printf.
	textRe = regexp.MustCompile("(?:\\$\\(|`)\\s*(?:cat|date|echo|printf)\\b")

	// operatorRe matches sums, variables cut short and elements.
	operatorRe = regexp.MustCompile(`\$\{\w+(?:[#%][^{}]*|\[\w+\])\}|\$\(\([\w \t$+*/%-]*\)\)`)

	// goneToRe matches directories entered and likely command paths.
	goneToRe = regexp.MustCompile(`(?:\b(?:cd|pushd)|\s-C)[ \t]+(?:--[ \t]+)?(?:\$\([^()]*\)|[^\s;&|()<>])+|(?:^|[;&|(\n]|\{\s|\b(?:do|then|else|if|while|time|nohup|timeout[ \t]+\w+)\s)\s*\.\.[^\s;&|()<>]*`)

	// parentRe matches a part "..", dotRe the value ".".
	parentRe = regexp.MustCompile(`(?:^|[^\w.])\.\.(?:[^\w.]|$)`)
	dotRe    = regexp.MustCompile(`=\.(?:[^\w./]|$)`)

	// teeRe matches tee and its arguments, teeOptionRe one option.
	teeRe       = regexp.MustCompile(`\btee((?:[ \t]+` + word + `)+)`)
	teeOptionRe = regexp.MustCompile(`^-[a-zA-Z=-]+$`)

	// inPlaceEditRe matches sed/perl in-place flags, short, combined or --in-place.
	inPlaceEditRe = regexp.MustCompile(`\b(sed|perl)\b[^|;&]*(?:--in-place|-[a-zA-Z0-9]*i[a-zA-Z0-9.]*)\b`)

	// searchCmdRe matches a search tool starting any command segment.
	searchCmdRe = regexp.MustCompile(`(?m)(?:^|[;&|(\n])\s*\b(grep|rg|ripgrep|ag|ack|find)\b`)

	// destructiveRmRe and destructiveRmSplitRe match recursive, forced rm.
	destructiveRmRe      = regexp.MustCompile(`\brm\b\s+(?:-[a-zA-Z]*(?:rf|fr|r[a-zA-Z]+f|f[a-zA-Z]+r)[a-zA-Z]*\b|--recursive\b[^|;&]*--force\b|--force\b[^|;&]*--recursive\b)`)
	destructiveRmSplitRe = regexp.MustCompile(`\brm\b[^|;&]*\s-[a-zA-Z]*r[a-zA-Z]*\b[^|;&]*\s-[a-zA-Z]*f[a-zA-Z]*\b|\brm\b[^|;&]*\s-[a-zA-Z]*f[a-zA-Z]*\b[^|;&]*\s-[a-zA-Z]*r[a-zA-Z]*\b`)

	// destructiveGitRe matches git push/checkout/switch, `reset --hard` and forced clean.
	destructiveGitRe = regexp.MustCompile(`\bgit\s+(?:push\b|checkout\b|switch\b|reset\b[^|;&]*--hard\b|clean\b[^|;&]*(?:-[a-zA-Z]*f[a-zA-Z]*\b|--force\b))`)
)

// unquote drops quotes and backslashes.
var unquote = strings.NewReplacer(`"`, "", "'", "", `\`, "")

// writes judges the files a command's redirects and tees write.
type writes struct {
	command     string
	parent, dot bool // some value has a part "..", or is "."
}

// newWrites reads the dots in command's values.
func newWrites(command string) writes {
	bare := goneToRe.ReplaceAllString(unquote.Replace(command), " ")
	return writes{command: command, parent: parentRe.MatchString(bare), dot: dotRe.MatchString(bare)}
}

// word returns command[start:end] less closing marks; open: one opens.
func (w writes) word(start, end int) (word string, open bool) {
	word = w.command[start:end]
	for _, mark := range []string{`"`, "'", "`"} {
		switch {
		case strings.Count(word, mark)%2 == 0:
		case strings.HasPrefix(word, mark) || strings.Count(w.command[:start], mark)%2 == 0:
			open = true
		default:
			i := strings.LastIndex(word, mark)
			word = word[:i] + word[i+1:]
		}
	}
	return word, open
}

// descriptor reports whether command[start:end] names an open descriptor.
func (w writes) descriptor(start, end int) bool {
	word, open := w.word(start, end)
	m := descriptorRe.FindStringSubmatch(word)
	if m == nil || w.parent && (open || strings.Contains(word, `\`)) {
		return false
	}
	// An escape such as \n ends it inside quotes only.
	before := w.command[:start]
	return m[1] == "" || (strings.Count(before, `"`)+strings.Count(before, "'"))%2 == 1
}

// scratch reports whether command[start:end] stays outside the project.
func (w writes) scratch(start, end int, tee bool) bool {
	word, open := w.word(start, end)
	switch {
	case !scratchRe.MatchString(word):
		return false
	case strings.HasSuffix(word, `\`) || word[0] != '/' && strings.Count(word, word[:1]) == 1:
		return false // the name goes on after a blank
	case word[0] == '\\' && strings.Count(w.command[:start], `"`)%2 == 0:
		return false // the name has a quote in it
	}
	path := knownRe.ReplaceAllString(word, "")
	bare := quotedRe.ReplaceAllString(operatorRe.ReplaceAllString(path, ""), "")
	if strings.ContainsAny(bare, "*?[") || tee && textRe.MatchString(bare) {
		return false // more names than one
	}
	if w.parent && (open || strings.ContainsAny(path, "$`{\\")) {
		return false // the part ".." may end up in it
	}
	path = unquote.Replace(expansionRe.ReplaceAllString(path, "$"))
	for part := range strings.SplitSeq(path, "/") {
		// Only dots, and variables that may add dots.
		if strings.Trim(part, ".$") == "" && (strings.Count(part, ".") > 1 || len(part) > 1 && (part[0] == '.' || w.dot)) {
			return false
		}
	}
	return true
}

// teeTargets returns the positions of files every tee writes.
func (w writes) teeTargets(start, end int) [][2]int {
	var targets [][2]int
	text := []byte(w.command[start:end])
	for _, m := range anyRedirectRe.FindAllIndex(text, -1) {
		redirect := string(text[m[0]:m[1]])
		// A substitution in its word may hold a tee.
		if inner := strings.TrimLeft(redirect, "&0123456789<>|- \t\r\n\f"); strings.Contains(inner, "tee") {
			targets = append(targets, w.teeTargets(start+m[1]-len(inner), start+m[1])...)
		}
		copy(text[m[0]:m[1]], strings.Repeat(" ", m[1]-m[0]))
	}
	for _, m := range teeRe.FindAllSubmatchIndex(text, -1) {
		options := true
		for _, arg := range wordRe.FindAllIndex(text[m[2]:m[3]], -1) {
			from, to := m[2]+arg[0], m[2]+arg[1]
			if text[from] == '#' {
				break // the rest is a comment
			}
			if options && teeOptionRe.Match(text[from:to]) {
				options = string(text[from:to]) != "--"
				continue
			}
			targets = append(targets, [2]int{start + from, start + to})
		}
	}
	return targets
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
	command = strings.ReplaceAll(command, "\\\n", "") // joins continued lines
	// In-place editing: sed -i, perl -i
	if m := inPlaceEditRe.FindString(command); m != "" {
		return fmt.Sprintf(
			"Error: command modifies files in-place (%s), bypassing the edit approval flow.\n"+
				"Use edit_file or write_file instead.",
			strings.TrimSpace(m),
		)
	}

	// tee to a project file
	files := newWrites(command)
	for _, at := range files.teeTargets(0, len(command)) {
		if !files.scratch(at[0], at[1], true) {
			return fmt.Sprintf(
				"Error: command writes to %s via tee, bypassing the edit approval flow.\n"+
					"Use edit_file or write_file instead.\n"+scratchHint,
				command[at[0]:at[1]],
			)
		}
	}

	// Output redirects to non-safe targets
	for _, m := range redirectRe.FindAllStringSubmatchIndex(command, -1) {
		if command[m[2]:m[3]] == "&" && files.descriptor(m[4], m[5]) {
			continue
		}
		if !files.scratch(m[4], m[5], false) {
			return fmt.Sprintf(
				"Error: command writes to %s via shell redirect, bypassing the edit approval flow.\n"+
					"Use edit_file or write_file instead.\n"+scratchHint,
				command[m[4]:m[5]],
			)
		}
	}

	return ""
}
