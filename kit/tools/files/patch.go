package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/latebit-io/nib/agent"
)

// The patch dialect OpenAI's models are trained on: "*** Begin Patch",
// then per file "*** Add File:", "*** Delete File:" or "*** Update File:"
// (with an optional "*** Move to:"), and "*** End Patch".
const (
	patchBegin  = "*** Begin Patch"
	patchEnd    = "*** End Patch"
	patchAdd    = "*** Add File: "
	patchDelete = "*** Delete File: "
	patchUpdate = "*** Update File: "
	patchMove   = "*** Move to: "
	patchEOF    = "*** End of File"
)

// patchOp is one file's change.
type patchOp struct {
	kind   string // "add", "delete" or "update"
	path   string
	moveTo string
	lines  []string // an added file's lines
	chunks []chunk
}

// chunk is one change in an updated file: anchors (the @@ lines) to find
// first, the lines it replaces and the lines it puts there.
type chunk struct {
	anchors  []string
	old, new []string
	eof      bool // the old lines end the file
}

// parsePatch reads a patch into its operations.
func parsePatch(text string) ([]patchOp, error) {
	rows := strings.Split(strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n")), "\n")
	if len(rows) < 2 || strings.TrimSpace(rows[0]) != patchBegin || strings.TrimSpace(rows[len(rows)-1]) != patchEnd {
		return nil, fmt.Errorf("a patch starts with %q and ends with %q", patchBegin, patchEnd)
	}
	var ops []patchOp
	for i := 1; i < len(rows)-1; {
		row := rows[i]
		var op patchOp
		add, isAdd := strings.CutPrefix(row, patchAdd)
		del, isDelete := strings.CutPrefix(row, patchDelete)
		upd, isUpdate := strings.CutPrefix(row, patchUpdate)
		switch {
		case isAdd:
			op = patchOp{kind: "add", path: strings.TrimSpace(add)}
			for i++; i < len(rows)-1 && !strings.HasPrefix(rows[i], "*** "); i++ {
				l, ok := strings.CutPrefix(rows[i], "+")
				if !ok {
					return nil, fmt.Errorf("line %d: an added file's lines start with +", i+1)
				}
				op.lines = append(op.lines, l)
			}
		case isDelete:
			op = patchOp{kind: "delete", path: strings.TrimSpace(del)}
			i++
		case isUpdate:
			op = patchOp{kind: "update", path: strings.TrimSpace(upd)}
			i++
			if to, ok := strings.CutPrefix(rows[i], patchMove); ok && i < len(rows)-1 {
				op.moveTo = strings.TrimSpace(to)
				i++
			}
			var err error
			if op.chunks, i, err = parseChunks(rows, i); err != nil {
				return nil, err
			}
			if len(op.chunks) == 0 && op.moveTo == "" {
				return nil, fmt.Errorf("%s: an update with no change", op.path)
			}
		default:
			return nil, fmt.Errorf("line %d: %q is not a file operation", i+1, row)
		}
		if op.path == "" {
			return nil, fmt.Errorf("line %d: no path", i)
		}
		ops = append(ops, op)
	}
	if len(ops) == 0 {
		return nil, errors.New("the patch changes no file")
	}
	return ops, nil
}

// parseChunks reads an update's chunks from rows[i:], up to the next
// file operation; it returns where it stopped.
func parseChunks(rows []string, i int) ([]chunk, int, error) {
	var chunks []chunk
	var cur *chunk
	next := func() {
		chunks = append(chunks, chunk{})
		cur = &chunks[len(chunks)-1]
	}
	for ; i < len(rows)-1; i++ {
		row := rows[i]
		switch {
		case strings.HasPrefix(row, "*** ") && strings.TrimSpace(row) == patchEOF:
			if cur == nil {
				return nil, i, fmt.Errorf("line %d: %s before any change", i+1, patchEOF)
			}
			cur.eof = true
			continue
		case strings.HasPrefix(row, "*** "):
			return chunks, i, nil
		case strings.HasPrefix(row, "@@"):
			// A new chunk, or another anchor for one with no lines yet.
			if cur == nil || len(cur.old)+len(cur.new) > 0 {
				next()
			}
			if a := strings.TrimSpace(row[2:]); a != "" {
				cur.anchors = append(cur.anchors, a)
			}
			continue
		}
		if cur == nil {
			next()
		}
		// A blank line is context: models drop the space before it.
		mark, text := byte(' '), ""
		if row != "" {
			mark, text = row[0], row[1:]
		}
		switch mark {
		case ' ':
			cur.old, cur.new = append(cur.old, text), append(cur.new, text)
		case '-':
			cur.old = append(cur.old, text)
		case '+':
			cur.new = append(cur.new, text)
		default:
			return nil, i, fmt.Errorf("line %d: a change's lines start with a space, - or +", i+1)
		}
	}
	return chunks, i, nil
}

// apply makes op's chunks of text, in order, each found after the last.
// A chunk found only with its indentation ignored is moved to the file's.
func (op patchOp) apply(text string) (string, error) {
	rows := lines(text)
	at := 0
	for n, c := range op.chunks {
		for _, a := range c.anchors {
			i, _ := find(rows, []string{a}, at, false, true)
			if i < 0 {
				return "", fmt.Errorf("%s: chunk %d: %q is not in the file", op.path, n+1, a)
			}
			at = i + 1
		}
		i, loose, repl := len(rows), false, c.new // only additions: at the end
		switch {
		case len(c.old) == 0 && len(c.anchors) > 0 && !c.eof:
			i = at // only additions, after the anchors
		case len(c.old) > 0:
			if i, loose = find(rows, c.old, at, c.eof, false); i < 0 {
				return "", notFound(op.path, text, strings.Join(c.old, "\n"), fmt.Sprintf("chunk %d", n+1))
			}
		}
		if loose && len(c.new) > 0 { // a deletion has no lines to move
			moved, err := reindent(strings.Join(c.new, "\n"), c.old, rows[i:i+len(c.old)], maxWriteBytes)
			if err != nil {
				return "", fmt.Errorf("%s: chunk %d matches only with other indentation, which cannot be carried over to its new lines", op.path, n+1)
			}
			repl = strings.Split(moved, "\n")
		}
		rows = slices.Concat(rows[:i], repl, rows[i+len(c.old):])
		at = i + len(repl)
	}
	if len(op.chunks) == 0 {
		return text, nil // a move alone: the content as it is
	}
	return unlines(rows), nil
}

// find returns where want first occurs in rows from from (at the end
// when eof), or -1: exact first, then trailing space, then both ends
// ignored (loose); an anchor (contains) may also lie within a line.
func find(rows, want []string, from int, eof, contains bool) (at int, loose bool) {
	same := []func(a, b string) bool{
		func(a, b string) bool { return a == b },
		func(a, b string) bool { return strings.TrimRight(a, " \t") == strings.TrimRight(b, " \t") },
		func(a, b string) bool { return strings.TrimSpace(a) == strings.TrimSpace(b) },
	}
	if contains {
		same = append(same, func(a, b string) bool { return strings.Contains(a, strings.TrimSpace(b)) })
	}
	start, last := from, len(rows)-len(want)
	if eof {
		start = max(from, last)
	}
	for pass, eq := range same {
		for i := start; i <= last; i++ {
			if slices.EqualFunc(rows[i:i+len(want)], want, eq) {
				return i, pass >= 2
			}
		}
	}
	return -1, false
}

// planned is one file's change, worked out before anything is written.
type planned struct {
	path, from string // from: the file it moves from, if any
	before     string
	after      string
	gone       bool // path is deleted
}

type patchArgs struct {
	Input string `json:"input" desc:"The whole patch, from *** Begin Patch to *** End Patch."`
}

// planPatch works out every file a patch changes, checking all of them
// before any is written.
func (t *Tools) planPatch(ctx context.Context, input string) ([]planned, error) {
	ops, err := parsePatch(input)
	if err != nil {
		return nil, err
	}
	var plan []planned
	seen := map[string]bool{}
	for _, op := range ops {
		// Each change is worked out against the file on disk, so a second
		// one to the same file would undo the first.
		for _, p := range []string{op.path, op.moveTo} {
			if p == "" {
				continue
			}
			// By the file a write reaches: f.txt, ./f.txt and a link to it are one.
			rel, err := t.rel(p)
			if err != nil {
				return nil, err
			}
			key, _, err := t.target(rel)
			if err != nil {
				return nil, err
			}
			if seen[key] {
				return nil, fmt.Errorf("the patch names %s twice; put its changes in one *** Update File", p)
			}
			seen[key] = true
		}
		switch op.kind {
		case "add":
			if _, err := t.readFile(ctx, op.path); !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("%s exists; use *** Update File", op.path)
			}
			after := unlines(op.lines)
			if len(after) > maxWriteBytes {
				return nil, fmt.Errorf("%s would be over the %d-byte write cap", op.path, maxWriteBytes)
			}
			plan = append(plan, planned{path: op.path, after: after})
		case "delete":
			data, err := t.readFile(ctx, op.path)
			if err != nil {
				return nil, err
			}
			plan = append(plan, planned{path: op.path, before: string(data), gone: true})
		case "update":
			data, err := t.readFile(ctx, op.path)
			if err != nil {
				return nil, err
			}
			after, err := op.apply(string(data))
			if err != nil {
				return nil, err
			}
			if len(after) > maxWriteBytes {
				return nil, fmt.Errorf("%s would be over the %d-byte write cap", op.path, maxWriteBytes)
			}
			if op.moveTo == "" {
				plan = append(plan, planned{path: op.path, before: string(data), after: after})
				continue
			}
			if _, err := t.readFile(ctx, op.moveTo); !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("%s exists; a move does not replace a file", op.moveTo)
			}
			plan = append(plan, planned{path: op.moveTo, from: op.path, before: string(data), after: after})
		}
	}
	return plan, nil
}

// patch applies a patch: every file is checked first, then written.
func (t *Tools) patch(ctx context.Context, args patchArgs) (string, error) {
	plan, err := t.planPatch(ctx, args.Input)
	if err != nil {
		return "", err
	}
	var done []string
	for _, p := range plan {
		if err := t.applyPlanned(ctx, p); err != nil {
			if len(done) > 0 {
				return "", fmt.Errorf("%w (already applied: %s)", err, strings.Join(done, ", "))
			}
			return "", err
		}
		done = append(done, p.summary())
	}
	return "Applied: " + strings.Join(done, ", ") + ".", nil
}

// applyPlanned writes one planned change.
func (t *Tools) applyPlanned(ctx context.Context, p planned) error {
	if p.gone {
		return t.remove(p.path)
	}
	if err := t.writeFile(ctx, p.path, p.after); err != nil {
		return err
	}
	if p.from != "" {
		return t.remove(p.from)
	}
	return nil
}

// summary names one planned change: A, M or D, or a move.
func (p planned) summary() string {
	switch {
	case p.gone:
		return "D " + p.path
	case p.from != "":
		return "R " + p.from + " -> " + p.path
	case p.before == "" && p.after != "":
		return "A " + p.path
	}
	return "M " + p.path
}

// remove deletes a regular file, or a link; never a directory.
func (t *Tools) remove(name string) error {
	p, err := t.rel(name)
	if err != nil {
		return err
	}
	info, err := t.root.Lstat(p)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%s is a directory", name)
	}
	return t.root.Remove(p)
}

// PatchTool returns the apply_patch tool over the same root.
func (t *Tools) PatchTool() agent.Tool {
	return agent.NewTool(PatchName, "Change files with a patch: *** Begin Patch, then for each file *** Add File: <path> "+
		"(lines with +), *** Delete File: <path>, or *** Update File: <path> (optionally *** Move to: <path>) with chunks "+
		"of context ( ), removed (-) and added (+) lines, each optionally after @@ <a line to find first>; *** End Patch. "+
		"Every file is checked before any is written.", t.patch)
}

// PreviewPatch is [Tools.PreviewEdit] for an apply_patch call: each
// file's diff under its name.
func (t *Tools) PreviewPatch(args string) string {
	var a patchArgs
	if err := json.Unmarshal([]byte(args), &a); err != nil {
		return ""
	}
	plan, err := t.planPatch(context.Background(), a.Input) // a policy has no context; see PreviewEdit
	if err != nil {
		return "(the patch would fail: " + err.Error() + ")"
	}
	parts := make([]string, 0, len(plan))
	for _, p := range plan {
		parts = append(parts, p.summary()+"\n"+diff(p.before, p.after))
	}
	return strings.Join(parts, "\n")
}

// PatchEdit is what an apply_patch call does to one file: each change
// as the text it takes out and the text it puts in.
type PatchEdit struct {
	Path  string
	Edits [][2]string
}

// PatchEdits returns the changes an apply_patch call's arguments make, a
// file at a time, a moved file under both its names; nil when they do
// not parse. A deleted file has no edits.
func PatchEdits(args string) []PatchEdit {
	var a patchArgs
	if json.Unmarshal([]byte(args), &a) != nil {
		return nil
	}
	ops, err := parsePatch(a.Input)
	if err != nil {
		return nil
	}
	var out []PatchEdit
	for _, op := range ops {
		var edits [][2]string
		if op.kind == "add" {
			edits = append(edits, [2]string{"", strings.Join(op.lines, "\n")})
		}
		for _, c := range op.chunks {
			edits = append(edits, [2]string{strings.Join(c.old, "\n"), strings.Join(c.new, "\n")})
		}
		out = append(out, PatchEdit{Path: op.path, Edits: edits})
		if op.moveTo != "" {
			out = append(out, PatchEdit{Path: op.moveTo, Edits: edits})
		}
	}
	return out
}

// PatchFiles returns every file an apply_patch call's arguments name,
// deleted and moved ones included, or nil when they do not parse.
func PatchFiles(args string) []string {
	_, _, all := patchFiles(args)
	return all
}

// patchFiles returns the files a patch leaves with new content, those it
// leaves gone (deleted, or moved away), and every file it names.
func patchFiles(args string) (changed, removed, all []string) {
	var a patchArgs
	if json.Unmarshal([]byte(args), &a) != nil {
		return nil, nil, nil
	}
	ops, err := parsePatch(a.Input)
	if err != nil {
		return nil, nil, nil
	}
	for _, op := range ops {
		all = append(all, op.path)
		switch {
		case op.kind == "delete":
			removed = append(removed, op.path)
		case op.moveTo != "":
			all, changed, removed = append(all, op.moveTo), append(changed, op.moveTo), append(removed, op.path)
		default:
			changed = append(changed, op.path)
		}
	}
	return changed, removed, all
}
