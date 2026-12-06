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

func (t *Tools) edit(ctx context.Context, args editArgs) (string, error) {
	c, err := t.planEdit(ctx, args)
	if err != nil {
		return "", err
	}
	if err := t.writeFile(ctx, args.Path, c.after); err != nil {
		return "", err
	}
	out := fmt.Sprintf("Replaced %d occurrence(s) in %s.", c.n, args.Path)
	if c.note != "" {
		out += " (" + c.note + ")"
	}
	return out, nil
}

// edited is a planned edit, not yet written.
type edited struct {
	before, after string
	n             int    // occurrences replaced
	note          string // how old_string was found, when not as sent
}

// planEdit plans an edit: exact, unnumbered, then loose match.
func (t *Tools) planEdit(ctx context.Context, args editArgs) (edited, error) {
	if args.OldString == "" {
		return edited{}, errors.New("old_string is empty; to create a file use write_file")
	}
	if args.OldString == args.NewString {
		return edited{}, errors.New("old_string and new_string are the same")
	}
	data, err := t.readFile(ctx, args.Path)
	if err != nil {
		return edited{}, err
	}
	text := string(data)
	old, repl := args.OldString, args.NewString
	var notes []string
	if !strings.Contains(text, old) {
		if o, ok := unnumber(old); ok {
			old, notes = o, append(notes, "line numbers dropped from old_string")
			// repl loses numbers only when every line has them.
			repl, _ = unnumber(repl)
		}
	}
	tooBig := fmt.Errorf("the edit would make %s larger than the %d-byte write cap", args.Path, maxWriteBytes)
	n := strings.Count(text, old)
	var after string
	switch {
	case n > 1 && !args.ReplaceAll:
		return edited{}, fmt.Errorf("old_string occurs %d times in %s; add surrounding lines to make it unique, or set replace_all", n, args.Path)
	case n > 0:
		// The result's size is checked before it is built.
		if int64(len(text))+int64(n)*(int64(len(repl))-int64(len(old))) > maxWriteBytes {
			return edited{}, tooBig
		}
		after = strings.ReplaceAll(text, old, repl)
	default:
		after, err = loose(text, old, repl)
		switch {
		case errors.Is(err, errNoMatch):
			return edited{}, notFound(args.Path, text, old, "old_string")
		case errors.Is(err, errOverCap):
			return edited{}, tooBig
		}
		n, notes = 1, append(notes, "matched with indentation ignored")
	}
	return edited{before: text, after: after, n: n, note: strings.Join(notes, "; ")}, nil
}

var (
	// errNoMatch is a loose match finding no single place.
	errNoMatch = errors.New("no single match")
	// errOverCap is an edit that exceeds the write cap.
	errOverCap = errors.New("over the write cap")
)

// unnumber strips read_file's numbers when each line has one.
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
		// "1\tx" is text: read_file pads the number to six places.
		if err != nil || (next >= 0 && n != next) || m[0] != fmt.Sprintf("%6d", n)+m[2] {
			return s, false
		}
		next, prefix[i], tabs = n+1, len(m[0]), tabs || m[2] != ""
	}
	for i := range rows {
		rows[i] = rows[i][prefix[i]:]
	}
	out := strings.Join(rows, "\n")
	// Bare numbers without any tab are text, not prefixes.
	if !tabs || strings.TrimSpace(out) == "" {
		return s, false
	}
	return out, true
}

// loose replaces old's single space-trimmed line match with repl.
func loose(text, old, repl string) (string, error) {
	if strings.TrimSpace(old) == "" {
		return "", errNoMatch
	}
	want := lines(old)
	rows := strings.SplitAfter(text, "\n")
	// Drops the empty row after a final newline.
	if rows[len(rows)-1] == "" {
		rows = rows[:len(rows)-1]
	}
	same := func(a, b string) bool { return strings.TrimSpace(a) == strings.TrimSpace(b) }
	at, start, offset := -1, 0, 0
	for i := 0; i+len(want) <= len(rows); i++ {
		if slices.EqualFunc(rows[i:i+len(want)], want, same) {
			if at >= 0 {
				return "", errNoMatch // found twice: which one is meant is a guess
			}
			at, start = i, offset
		}
		offset += len(rows[i])
	}
	if at < 0 {
		return "", errNoMatch
	}
	got := rows[at : at+len(want)]
	end := start + len(strings.Join(got, ""))
	if !strings.HasSuffix(old, "\n") {
		last := got[len(got)-1]
		end -= len(last) - len(strings.TrimRight(last, "\r\n"))
	}
	moved, err := reindent(repl, want, got, maxWriteBytes-(len(text)-(end-start)))
	if err != nil {
		return "", err
	}
	return text[:start] + moved + text[end:], nil
}

// reindent moves repl's lines from from's indentation to to's.
func reindent(repl string, from, to []string, budget int) (string, error) {
	indent := map[string]string{}
	for i, line := range from {
		if strings.TrimSpace(line) == "" {
			continue
		}
		a, b := lead(line), lead(to[i])
		if prev, seen := indent[a]; seen && prev != b {
			return "", errNoMatch
		}
		indent[a] = b
	}
	// Longest first: a line takes its nearest indentation.
	keys := slices.SortedFunc(maps.Keys(indent), func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	rows := strings.Split(repl, "\n")
	size := 0
	for i, line := range rows {
		k, mapped := "", false
		if strings.TrimSpace(line) != "" { // a blank line keeps what it has
			if j := slices.IndexFunc(keys, func(k string) bool { return strings.HasPrefix(line, k) }); j >= 0 {
				k, mapped = keys[j], true
			}
		}
		// The size is counted before the line is built.
		grow := len(line) + 1
		if mapped {
			grow += len(indent[k]) - len(k)
		}
		if size += grow; size > budget+1 {
			return "", errOverCap
		}
		if !mapped {
			continue
		}
		rows[i] = indent[k] + line[len(k):]
		// A line left with mixed indentation is no match.
		if mixed(lead(rows[i])) && !mixed(lead(line)) {
			return "", errNoMatch
		}
	}
	return strings.Join(rows, "\n"), nil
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
	// regionContext is the context lines a failed edit shows.
	regionContext = 3
	// maxRegionLines and maxRegionBytes bound what it shows.
	maxRegionLines = 40
	maxRegionBytes = 4 << 10
)

// notFound returns the not-found error, showing the nearest lines.
func notFound(name, text, old, what string) error {
	plain := what + " was not found in %s; read the file and copy the text exactly"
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
	for i := from; i < to; i++ {
		// Leaves 8 bytes for the number and tab.
		room := maxRegionBytes - b.Len() - 8
		if room <= 0 {
			break
		}
		row := rows[i]
		if len(row) > room {
			row, to = strings.ToValidUTF8(row[:room], "")+"…", i+1
		}
		numberLine(&b, i+1, row)
	}
	return fmt.Errorf(plain+". The nearest lines are:\n%s", name, b.String())
}
