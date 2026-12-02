package pluginstore

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/kit/internal/atomicfile"
)

// A plugin keeps its manifest in nibManifestDir when it was written for
// nib, and is then left as written; one for Claude Code has the other.
const (
	nibManifestDir    = "." + brand.Name + "-plugin"
	claudeManifestDir = ".claude-plugin"
)

// rebrandLimit is the largest file read for the rename: a plugin's text
// is far smaller, and what is larger is data.
const rebrandLimit = 1 << 20

var (
	mention = regexp.MustCompile(`(?i)claude`)
	// otherProducts follow the name where it is not the agent that is
	// meant: a model or another program keeps its own name.
	otherProducts = regexp.MustCompile(`^ (?:Opus|Sonnet|Haiku|Desktop|Cowork|API|[0-9])`)
	codeSuffix    = regexp.MustCompile(`(?i)^ code\b`)
	// proseExt are the files a person or the model reads as text.
	proseExt = []string{".md", ".mdx", ".markdown", ".txt"}
	// pluginVars are the variables nib sets for a plugin, under its own
	// prefix and Claude Code's. Any other CLAUDE_ name is another program's.
	pluginVars = []string{"PLUGIN_ROOT", "PLUGIN_DATA", "PROJECT_DIR"}
	// commentLine is a line that is a comment in the languages plugins use.
	commentLine = regexp.MustCompile(`^\s*(?:#|//|/\*|<!--)`)
	// fence opens or closes a block of code in Markdown: its marker, and
	// the language of a block it opens.
	fence = regexp.MustCompile("^\\s*(`{3,}|~{3,})\\s*([^\\s`]*)")
	// shells are the languages whose lines are commands. A block that
	// names none is taken for one of them.
	shells = []string{"", "sh", "bash", "zsh", "fish", "shell", "console", "shell-session", "terminal"}
	// shellWords are the words of a shell a command may follow.
	shellWords = []string{"if", "then", "else", "elif", "do", "while", "until", "!", "sudo", "exec", "time"}
	// assignment is a shell word that sets a variable for one command.
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=\S*$`)
	// description is a JSON description, which is text for a person.
	description = regexp.MustCompile(`("description"\s*:\s*")((?:[^"\\]|\\.)*)(")`)
)

// renameMode says how much of a text is renamed.
type renameMode int

const (
	// renameCode changes the manifest directory and nib's variables only.
	renameCode renameMode = iota
	// renameComment also changes the agent's name.
	renameComment
	// renameExample changes those two and a claude that starts a command.
	// Anywhere else in an example it may be a class or a string.
	renameExample
	// renameProse also changes a lowercase claude: there it is the command.
	renameProse
)

// rebrand makes the Claude Code plugin copied to dir nib's own: its
// manifest directory, the variables nib sets for it, and the agent's
// name in its text. It returns how many mentions it changed.
func rebrand(dir string) (int, error) {
	from, to := filepath.Join(dir, claudeManifestDir), filepath.Join(dir, nibManifestDir)
	if err := os.Rename(from, to); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("pluginstore: rename the manifest directory: %w", err)
	}
	changed := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		// Only a plain file: writing through a link would reach outside the copy.
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > rebrandLimit {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
			return nil
		}
		text, n := rebrandFile(string(data), strings.ToLower(filepath.Ext(path)))
		if n == 0 {
			return nil
		}
		changed += n
		// Replaced, not written into: a read-only file cannot be opened to write.
		return atomicfile.Write(path, []byte(text), 0o755, info.Mode().Perm())
	})
	if err != nil {
		return changed, fmt.Errorf("pluginstore: rename Claude to %s: %w", brand.Name, err)
	}
	return changed, nil
}

// rebrandFile renames the mentions of Claude in a file's text. Prose is
// renamed throughout. In code only comments and JSON descriptions are:
// elsewhere the name may be a class, a string a test compares, a program.
func rebrandFile(text, ext string) (string, int) {
	n := 0
	lines := strings.SplitAfter(text, "\n")
	if slices.Contains(proseExt, ext) {
		// A fenced block is an example: a shell's commands are nib's, other
		// code is not. It ends at a marker as long as its own, with no language.
		open, inside := "", renameProse
		for i, line := range lines {
			mode := inside
			if m := fence.FindStringSubmatch(line); m != nil {
				mode = renameCode
				switch {
				case open == "":
					open, inside = m[1], renameCode
					if slices.Contains(shells, strings.ToLower(m[2])) {
						inside = renameExample
					}
				case m[1][0] == open[0] && len(m[1]) >= len(open) && m[2] == "":
					open, inside = "", renameProse
				}
			}
			var k int
			lines[i], k = rebrandText(line, mode)
			n += k
		}
		return strings.Join(lines, ""), n
	}
	if ext == ".json" {
		text = description.ReplaceAllStringFunc(text, func(m string) string {
			parts := description.FindStringSubmatch(m)
			value, k := rebrandText(parts[2], renameProse)
			n += k
			return parts[1] + value + parts[3]
		})
	}
	lines = strings.SplitAfter(text, "\n")
	for i, line := range lines {
		mode := renameCode
		if commentLine.MatchString(line) {
			mode = renameComment
		}
		var k int
		lines[i], k = rebrandText(line, mode)
		n += k
	}
	return strings.Join(lines, ""), n
}

// rebrandText renames the mentions of Claude in s as mode allows, counting
// them. A name inside a longer one (a URL, a path, a model) names
// something else and always stays.
func rebrandText(s string, mode renameMode) (string, int) {
	var out strings.Builder
	last, n := 0, 0
	for _, m := range mention.FindAllStringIndex(s, -1) {
		start, end := m[0], m[1]
		if start < last {
			continue
		}
		word, after := s[start:end], s[end:]
		var repl string
		switch {
		case word == "CLAUDE" && pluginVar(after) && !joinsBefore(s[:start]):
			repl = strings.TrimSuffix(brand.EnvPrefix, "_")
		case manifestDir(s[:start], word+after):
			repl = brand.Name
		case mode == renameCode, joinsBefore(s[:start]), joinsAfter(after):
			continue
		case word == "claude" && mode == renameComment, word != "claude" && mode == renameExample:
			continue
		case mode == renameExample && (!startsCommand(s[:start]) || strings.HasPrefix(strings.TrimLeft(after, " \t"), "=")):
			continue
		case otherProducts.MatchString(after):
			continue
		default:
			repl = brand.Name
			end += len(codeSuffix.FindString(after))
		}
		out.WriteString(s[last:start])
		out.WriteString(repl)
		last = end
		n++
	}
	if n == 0 {
		return s, 0
	}
	out.WriteString(s[last:])
	return out.String(), n
}

// startsCommand reports whether a word after before is where a shell reads
// a command: first on its line, after a prompt, a pipe, a list operator or
// "$(", or after a word such as if or sudo that is itself there.
func startsCommand(before string) bool {
	// Right after "=" the word is a value being set, not a command.
	if strings.HasSuffix(before, "=") {
		return false
	}
	line := before[strings.LastIndexByte(before, '\n')+1:]
	line = strings.TrimRight(line, " \t")
	if line == "" || strings.IndexByte("$|&;(`", line[len(line)-1]) >= 0 {
		return true
	}
	// After sudo, say, only where sudo is the command and not an argument;
	// a variable set for the command, as in DEBUG=1 claude, is looked past.
	word := strings.LastIndexAny(line, " \t") + 1
	if !slices.Contains(shellWords, line[word:]) && !assignment.MatchString(line[word:]) {
		return false
	}
	return startsCommand(line[:word])
}

// pluginVar reports whether after, which follows CLAUDE, completes one
// of the variables nib sets.
func pluginVar(after string) bool {
	rest, ok := strings.CutPrefix(after, "_")
	return ok && slices.ContainsFunc(pluginVars, func(name string) bool {
		tail, ok := strings.CutPrefix(rest, name)
		return ok && (tail == "" || !nameByte(tail[0]))
	})
}

// manifestDir reports whether from, with before ahead of it, is Claude
// Code's manifest directory: its whole name, as in a path.
func manifestDir(before, from string) bool {
	tail, ok := strings.CutPrefix(from, strings.TrimPrefix(claudeManifestDir, "."))
	if !ok || !strings.HasSuffix(before, ".") || tail != "" && (nameByte(tail[0]) || tail[0] == '-') {
		return false
	}
	return len(before) < 2 || !nameByte(before[len(before)-2])
}

// joinsBefore reports whether what precedes a mention makes it part of
// a longer name: a letter, or the punctuation of a path or an address.
func joinsBefore(before string) bool {
	if before == "" {
		return false
	}
	c := before[len(before)-1]
	return nameByte(c) || strings.IndexByte(".-/@~", c) >= 0
}

// joinsAfter reports the same of what follows: a letter, or punctuation
// with a name behind it, which the full stop of a sentence has not.
func joinsAfter(after string) bool {
	if after == "" {
		return false
	}
	if nameByte(after[0]) {
		return true
	}
	return len(after) > 1 && strings.IndexByte(".-/:@", after[0]) >= 0 && nameByte(after[1])
}

// nameByte reports whether c can be part of an identifier.
func nameByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
