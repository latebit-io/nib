package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

const (
	// diffContext is how many unchanged lines a hunk shows around a change.
	diffContext = 2
	// maxDiffLines bounds a preview; the rest is counted.
	maxDiffLines = 60
	// maxDiffCells bounds the table that matches the changed lines. Past
	// it, the changed region is shown as removed, then added.
	maxDiffCells = 1 << 20
)

// PreviewEdit shows what an edit_file call's raw arguments would change,
// as unified-diff lines, without changing anything: for the person asked
// to approve it. A call that would fail says why.
func (t *Tools) PreviewEdit(args string) string {
	var a editArgs
	if err := json.Unmarshal([]byte(args), &a); err != nil {
		return ""
	}
	// A policy is given no context. An editor read is still bounded,
	// by the editor's own timeout.
	c, err := t.planEdit(context.Background(), a)
	if err != nil {
		return "(the edit would fail: " + err.Error() + ")"
	}
	return diff(c.before, c.after)
}

// PreviewWrite is [Tools.PreviewEdit] for a write_file call.
func (t *Tools) PreviewWrite(args string) string {
	var a writeArgs
	if err := json.Unmarshal([]byte(args), &a); err != nil {
		return ""
	}
	data, err := t.readFile(context.Background(), a.Path) // a policy has no context; see PreviewEdit
	switch {
	case errors.Is(err, fs.ErrNotExist):
		data = nil // a new file
	case err != nil:
		// The write may still replace it: say so rather than show it as new.
		return "(replaces a file that cannot be shown: " + err.Error() + ")"
	}
	return diff(string(data), a.Content)
}

// noNewline follows a last line that has no newline, as diff prints it.
const noNewline = "\n\\ No newline at end of file"

// diffLines is [lines], with the last line marked when it has no
// newline: a newline added or removed is then a changed line.
func diffLines(text string) []string {
	out := lines(text)
	if text != "" && !strings.HasSuffix(text, "\n") {
		out[len(out)-1] += noNewline
	}
	return out
}

// diff returns the lines that differ between a and b with a little
// context, in unified-diff style, at most maxDiffLines of them.
func diff(a, b string) string {
	x, y := diffLines(a), diffLines(b)
	// Unchanged ends are common and cheap to drop before matching.
	pre := 0
	for pre < len(x) && pre < len(y) && x[pre] == y[pre] {
		pre++
	}
	suf := 0
	for suf < len(x)-pre && suf < len(y)-pre && x[len(x)-1-suf] == y[len(y)-1-suf] {
		suf++
	}
	ops := script(x[pre:len(x)-suf], y[pre:len(y)-suf])
	if len(ops) == 0 {
		return "(no change)"
	}
	// Context from the ends that were dropped.
	var all []string
	for _, l := range x[max(pre-diffContext, 0):pre] {
		all = append(all, " "+l)
	}
	all = append(all, ops...)
	for _, l := range x[len(x)-suf : min(len(x)-suf+diffContext, len(x))] {
		all = append(all, " "+l)
	}
	all = shorten(all)
	out := fmt.Sprintf("@@ line %d @@\n", max(pre-diffContext, 0)+1)
	shown := all[:min(len(all), maxDiffLines)]
	out += strings.Join(shown, "\n")
	if rest := len(all) - len(shown); rest > 0 {
		out += fmt.Sprintf("\n… %d more lines", rest)
	}
	return out
}

// shorten keeps the changed lines and diffContext unchanged ones around
// each; a longer unchanged run between changes becomes one "…" line.
func shorten(ops []string) []string {
	near := make([]bool, len(ops))
	for i, op := range ops {
		if op[0] != ' ' {
			for k := max(i-diffContext, 0); k <= min(i+diffContext, len(ops)-1); k++ {
				near[k] = true
			}
		}
	}
	var out []string
	for i, op := range ops {
		switch {
		case near[i]:
			out = append(out, op)
		case len(out) > 0 && out[len(out)-1] != "…":
			out = append(out, "…")
		}
	}
	return out
}

// script returns the edit from x to y: unchanged lines with a space,
// removed with -, added with +.
func script(x, y []string) []string {
	if len(x)*len(y) > maxDiffCells {
		var out []string
		for _, l := range x {
			out = append(out, "-"+l)
		}
		for _, l := range y {
			out = append(out, "+"+l)
		}
		return out
	}
	// lcs(i, j) is the longest common subsequence of x[i:] and y[j:], in
	// one table: a row per line of x, a column per line of y, plus one.
	w := len(y) + 1
	table := make([]int32, (len(x)+1)*w)
	lcs := func(i, j int) int32 { return table[i*w+j] }
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				table[i*w+j] = lcs(i+1, j+1) + 1
			} else {
				table[i*w+j] = max(lcs(i+1, j), lcs(i, j+1))
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			out = append(out, " "+x[i])
			i, j = i+1, j+1
		// Removed before added, as diff prints them.
		case i < len(x) && (j == len(y) || lcs(i+1, j) >= lcs(i, j+1)):
			out = append(out, "-"+x[i])
			i++
		default:
			out = append(out, "+"+y[j])
			j++
		}
	}
	return out
}
