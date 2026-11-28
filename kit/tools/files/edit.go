package files

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type editArgs struct {
	Path       string `json:"path" desc:"File to edit, relative to the working directory or absolute inside the project."`
	OldString  string `json:"old_string" desc:"Exact text to replace. Must differ from new_string."`
	NewString  string `json:"new_string" desc:"Text to put in its place. Empty deletes old_string."`
	ReplaceAll bool   `json:"replace_all,omitempty" desc:"Replace every occurrence instead of requiring exactly one."`
}

func (t *Tools) edit(_ context.Context, args editArgs) (string, error) {
	c, err := t.planEdit(args)
	if err != nil {
		return "", err
	}
	if err := t.writeFile(args.Path, c.after); err != nil {
		return "", err
	}
	out := fmt.Sprintf("Replaced %d occurrence(s) in %s.", c.n, args.Path)
	if c.note != "" {
		out += " (" + c.note + ")"
	}
	return out, nil
}

// edited is an edit worked out against a file, not yet written.
type edited struct {
	before, after string
	n             int    // occurrences replaced
	note          string // how old_string was found, when not as sent
}

// planEdit works out what an edit makes of the file. old_string is
// looked for as sent, then without read_file's line numbers, then line by
// line with indentation ignored, when that finds exactly one place.
func (t *Tools) planEdit(args editArgs) (edited, error) {
	if args.OldString == "" {
		return edited{}, errors.New("old_string is empty; to create a file use write_file")
	}
	if args.OldString == args.NewString {
		return edited{}, errors.New("old_string and new_string are the same")
	}
	data, err := t.readFile(args.Path)
	if err != nil {
		return edited{}, err
	}
	text := string(data)
	old, repl := args.OldString, args.NewString
	var notes []string
	if !strings.Contains(text, old) {
		if o, ok := unnumber(old); ok {
			old, notes = o, append(notes, "line numbers dropped from old_string")
			repl, _ = unnumber(repl)
		}
	}
	tooBig := func(size int64) error {
		return fmt.Errorf("the edit would make %s %d bytes, over the %d-byte write cap", args.Path, size, maxWriteBytes)
	}
	n := strings.Count(text, old)
	var after string
	switch {
	case n > 1 && !args.ReplaceAll:
		return edited{}, fmt.Errorf("old_string occurs %d times in %s; add surrounding lines to make it unique, or set replace_all", n, args.Path)
	case n > 0:
		// Checked before building it: a short string replaced many times by
		// a long one can be far larger than anything the write cap allows.
		if grown := int64(len(text)) + int64(n)*(int64(len(repl))-int64(len(old))); grown > maxWriteBytes {
			return edited{}, tooBig(grown)
		}
		after = strings.ReplaceAll(text, old, repl)
	default:
		var found bool
		if after, found = loose(text, old, repl); !found {
			return edited{}, notFound(args.Path, text, old)
		}
		if len(after) > maxWriteBytes {
			return edited{}, tooBig(int64(len(after)))
		}
		n, notes = 1, append(notes, "matched with indentation ignored")
	}
	return edited{before: text, after: after, n: n, note: strings.Join(notes, "; ")}, nil
}

// unnumber returns s without the line numbers read_file puts before each
// line, when every line that is not empty has one and they run in sequence.
func unnumber(s string) (string, bool) {
	rows := strings.Split(s, "\n")
	prefix := make([]int, len(rows))
	next, tabs := -1, false
	for i, row := range rows {
		if row == "" {
			continue
		}
		m := numbered.FindStringSubmatch(row)
		if m == nil {
			return s, false
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || (next >= 0 && n != next) {
			return s, false
		}
		next, prefix[i], tabs = n+1, len(m[0]), tabs || m[2] != ""
	}
	for i := range rows {
		rows[i] = rows[i][prefix[i]:]
	}
	out := strings.Join(rows, "\n")
	// Bare numbers are text, not prefixes, unless a tab shows otherwise.
	if !tabs || strings.TrimSpace(out) == "" {
		return s, false
	}
	return out, true
}

// loose finds old in text line by line, space at either end ignored, and
// replaces it when found exactly once, with repl moved to the file's
// indentation ([reindent]; when that cannot be done, nothing is replaced).
func loose(text, old, repl string) (string, bool) {
	if strings.TrimSpace(old) == "" {
		return "", false
	}
	want := lines(old)
	rows := strings.SplitAfter(text, "\n")
	same := func(a, b string) bool { return strings.TrimSpace(a) == strings.TrimSpace(b) }
	at, start, offset := -1, 0, 0
	for i := 0; i+len(want) <= len(rows); i++ {
		if slices.EqualFunc(rows[i:i+len(want)], want, same) {
			if at >= 0 {
				return "", false // found twice: which one is meant is a guess
			}
			at, start = i, offset
		}
		offset += len(rows[i])
	}
	if at < 0 {
		return "", false
	}
	got := rows[at : at+len(want)]
	end := start + len(strings.Join(got, ""))
	if !strings.HasSuffix(old, "\n") {
		last := got[len(got)-1]
		end -= len(last) - len(strings.TrimRight(last, "\r\n"))
	}
	moved, ok := reindent(repl, want, got)
	if !ok {
		return "", false
	}
	return text[:start] + moved + text[end:], true
}

// reindent moves repl's lines from the indentation of from to that of
// to, line for line. It fails when one indentation in from stands for two
// in to; a line indented deeper keeps what it has beyond the nearest one.
func reindent(repl string, from, to []string) (string, bool) {
	indent := map[string]string{}
	for i, line := range from {
		if strings.TrimSpace(line) == "" {
			continue
		}
		a, b := lead(line), lead(to[i])
		if prev, seen := indent[a]; seen && prev != b {
			return "", false
		}
		indent[a] = b
	}
	// Longest first, so a line takes the nearest indentation it starts with.
	keys := slices.SortedFunc(maps.Keys(indent), func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	rows := strings.Split(repl, "\n")
	for i, line := range rows {
		if strings.TrimSpace(line) == "" {
			continue
		}
		for _, k := range keys {
			if !strings.HasPrefix(line, k) {
				continue
			}
			rows[i] = indent[k] + line[len(k):]
			// Spaces left after tabs would be a guess at the file's width.
			if mixed(lead(rows[i])) && !mixed(lead(line)) {
				return "", false
			}
			break
		}
	}
	return strings.Join(rows, "\n"), true
}

// lead is a line's leading spaces and tabs.
func lead(line string) string {
	return line[:len(line)-len(strings.TrimLeft(line, " \t"))]
}

// mixed reports whether an indentation has both tabs and spaces.
func mixed(indent string) bool {
	return strings.Contains(indent, " ") && strings.Contains(indent, "\t")
}

const (
	// regionContext is how many lines around the nearest match a failed
	// edit shows, before and after.
	regionContext = 3
	// maxRegionLines and maxRegionBytes bound what it shows.
	maxRegionLines = 40
	maxRegionBytes = 4 << 10
)

// notFound is the error for an old_string the file does not hold. It
// shows the lines around the first one that matches old_string's first
// line, so the model can copy the text without reading the file again.
func notFound(name, text, old string) error {
	const plain = "old_string was not found in %s; read the file and copy the text exactly"
	want := lines(old)
	i := slices.IndexFunc(want, func(s string) bool { return strings.TrimSpace(s) != "" })
	if i < 0 {
		return fmt.Errorf(plain, name)
	}
	first := strings.TrimSpace(want[i])
	rows := lines(text)
	at := slices.IndexFunc(rows, func(s string) bool { return strings.TrimSpace(s) == first })
	if at < 0 && len(first) >= 8 {
		at = slices.IndexFunc(rows, func(s string) bool { return strings.Contains(s, first) })
	}
	if at < 0 {
		return fmt.Errorf(plain, name)
	}
	from := max(at-regionContext, 0)
	to := min(at+len(want)+regionContext, len(rows), from+maxRegionLines)
	var b strings.Builder
	for i := from; i < to && b.Len() < maxRegionBytes; i++ {
		numberLine(&b, i+1, rows[i])
	}
	return fmt.Errorf(plain+". The nearest lines are:\n%s", name, b.String())
}
