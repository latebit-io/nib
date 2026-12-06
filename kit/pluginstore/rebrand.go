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

// nibManifestDir holds a nib plugin's manifest; claudeManifestDir Claude Code's.
const (
	nibManifestDir    = "." + brand.Name + "-plugin"
	claudeManifestDir = ".claude-plugin"
)

// rebrandLimit is the largest file read for the rename.
const rebrandLimit = 1 << 20

var (
	mention = regexp.MustCompile(`(?i)claude`)
	// otherProducts matches what follows Claude in another product's name.
	otherProducts = regexp.MustCompile(`^ (?:Opus|Sonnet|Haiku|Desktop|Cowork|API|[0-9])`)
	codeSuffix    = regexp.MustCompile(`(?i)^ code\b`)
	// proseExt lists the extensions of prose files.
	proseExt = []string{".md", ".mdx", ".markdown", ".txt"}
	// pluginVars are the variables nib sets for a plugin.
	pluginVars = []string{"PLUGIN_ROOT", "PLUGIN_DATA", "PROJECT_DIR"}
	// commentLine matches a line that is a comment.
	commentLine = regexp.MustCompile(`^\s*(?:#|//|/\*|<!--)`)
	// fence matches a Markdown fence, capturing marker and language.
	fence = regexp.MustCompile("^\\s*(`{3,}|~{3,})\\s*([^\\s`]*)")
	// shells are the fence languages whose lines are commands.
	shells = []string{"", "sh", "bash", "zsh", "fish", "shell", "console", "shell-session", "terminal"}
	// shellWords are the shell words a command may follow.
	shellWords = []string{"if", "then", "else", "elif", "do", "while", "until", "!", "sudo", "exec", "time"}
	// assignment matches a shell word that sets a variable.
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=\S*$`)
	// description matches a JSON description field, capturing its text.
	description = regexp.MustCompile(`("description"\s*:\s*")((?:[^"\\]|\\.)*)(")`)
)

// renameMode says how much of a text is renamed.
type renameMode int

const (
	// renameCode changes the manifest directory and nib's variables only.
	renameCode renameMode = iota
	// renameComment also changes the agent's name.
	renameComment
	// renameExample adds to renameCode a claude starting a command.
	renameExample
	// renameProse changes the agent's name, a lowercase claude included.
	renameProse
)

// rebrand renames dir's plugin for nib, counting mentions changed.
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
		// Only a regular file is rewritten.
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
		// The file is replaced, with its permissions kept.
		return atomicfile.Write(path, []byte(text), 0o755, info.Mode().Perm())
	})
	if err != nil {
		return changed, fmt.Errorf("pluginstore: rename Claude to %s: %w", brand.Name, err)
	}
	return changed, nil
}

// rebrandFile renames Claude in prose, comments and JSON descriptions.
func rebrandFile(text, ext string) (string, int) {
	n := 0
	lines := strings.SplitAfter(text, "\n")
	if slices.Contains(proseExt, ext) {
		// Shell fences rename as examples, other fences as code.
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

// rebrandText renames Claude in s per mode, counting changes.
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

// startsCommand reports whether a command may follow before.
func startsCommand(before string) bool {
	// A word right after "=" is a value.
	if strings.HasSuffix(before, "=") {
		return false
	}
	line := before[strings.LastIndexByte(before, '\n')+1:]
	line = strings.TrimRight(line, " \t")
	if line == "" || strings.IndexByte("$|&;(`", line[len(line)-1]) >= 0 {
		return true
	}
	// A shell word or assignment before is looked past.
	word := strings.LastIndexAny(line, " \t") + 1
	if !slices.Contains(shellWords, line[word:]) && !assignment.MatchString(line[word:]) {
		return false
	}
	return startsCommand(line[:word])
}

// pluginVar reports whether after completes a variable nib sets.
func pluginVar(after string) bool {
	rest, ok := strings.CutPrefix(after, "_")
	return ok && slices.ContainsFunc(pluginVars, func(name string) bool {
		tail, ok := strings.CutPrefix(rest, name)
		return ok && (tail == "" || !nameByte(tail[0]))
	})
}

// manifestDir reports whether from names Claude Code's manifest directory.
func manifestDir(before, from string) bool {
	tail, ok := strings.CutPrefix(from, strings.TrimPrefix(claudeManifestDir, "."))
	if !ok || !strings.HasSuffix(before, ".") || tail != "" && (nameByte(tail[0]) || tail[0] == '-') {
		return false
	}
	return len(before) < 2 || !nameByte(before[len(before)-2])
}

// joinsBefore reports whether before ends inside a longer name.
func joinsBefore(before string) bool {
	if before == "" {
		return false
	}
	c := before[len(before)-1]
	return nameByte(c) || strings.IndexByte(".-/@~", c) >= 0
}

// joinsAfter reports whether after continues a longer name.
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
