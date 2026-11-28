package files

import (
	"errors"
	"io/fs"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/latebit-io/nib/kit/internal/filecap"
)

// maxIgnoreBytes caps one .gitignore file.
const maxIgnoreBytes = 256 << 10

// ignore is the .gitignore rules for one directory: its own file's,
// then its parents' through parent. A nearer file decides first.
type ignore struct {
	parent *ignore
	depth  int // segments in the directory's path from the root
	rules  []rule
}

// rule is one .gitignore pattern.
type rule struct {
	pattern  []string // slash-separated segments; ** spans any number
	negate   bool     // a leading !: the path is kept
	dirOnly  bool     // a trailing /: directories only
	anchored bool     // a slash before the end: matched from the file's directory
}

// ignoreIn returns the rules for dir, a child of the directory parent
// is for: parent's, with dir's own .gitignore first when it has one.
func (t *Tools) ignoreIn(parent *ignore, dir string, extra ...rule) *ignore {
	rules := append(extra, t.readRules(path.Join(dir, ".gitignore"))...)
	if len(rules) == 0 {
		return parent
	}
	depth := 0
	if dir != "." {
		depth = strings.Count(dir, "/") + 1
	}
	return &ignore{parent: parent, depth: depth, rules: rules}
}

// readRules parses one ignore file; one that is missing has no rules,
// and so has a link: git does not follow a linked .gitignore either.
func (t *Tools) readRules(name string) []rule {
	info, err := t.root.Lstat(name)
	if err == nil && info.Mode()&fs.ModeSymlink != 0 {
		slog.Debug("files: linked ignore file not read", "file", name)
		return nil
	}
	var data []byte
	if err == nil {
		data, err = filecap.ReadRoot(t.root, name, maxIgnoreBytes)
	}
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Debug("files: ignore file not read", "file", name, "err", err)
		}
		return nil
	}
	var rules []rule
	for line := range strings.Lines(string(data)) {
		line = strings.TrimRight(line, "\r\n")
		// Trailing spaces go, unless escaped: "notes\ " names "notes ".
		for strings.HasSuffix(line, " ") && !strings.HasSuffix(line, `\ `) {
			line = line[:len(line)-1]
		}
		if line == "" || line[0] == '#' {
			continue // \# and \! stay escaped: path.Match reads them literally
		}
		var r rule
		if line[0] == '!' {
			r.negate, line = true, line[1:]
		}
		if trimmed := strings.TrimSuffix(line, "/"); trimmed != line {
			r.dirOnly, line = true, trimmed
		}
		r.anchored = strings.Contains(line, "/")
		var err error
		if r.pattern, err = segments(strings.TrimPrefix(line, "/")); err != nil || line == "" {
			continue // git skips a pattern it cannot read; so does this
		}
		// "dir/**" is what is inside dir, not dir: then "!dir/keep" can apply.
		if n := len(r.pattern); n > 1 && r.pattern[n-1] == "**" {
			r.pattern = append(r.pattern[:n-1], "*", "**")
		}
		rules = append(rules, r)
	}
	return rules
}

// ignored reports whether name, slash-separated from the root and below
// the directory i is for, is left out. The last rule to match decides.
func (i *ignore) ignored(name string, isDir bool) bool {
	if i == nil {
		return false
	}
	parts := strings.Split(name, "/")
	for s := i; s != nil; s = s.parent {
		for _, r := range slices.Backward(s.rules) {
			if r.dirOnly && !isDir {
				continue
			}
			var hit bool
			if r.anchored {
				hit = match(r.pattern, parts[s.depth:])
			} else {
				// A pattern without a slash matches the name, at any depth.
				hit, _ = path.Match(r.pattern[0], parts[len(parts)-1])
			}
			if hit {
				return !r.negate
			}
		}
	}
	return false
}

// walk tracks the rules for each directory one fs.WalkDir visits.
type walk struct {
	t     *Tools
	start string
	dirs  map[string]*ignore
}

// walkFrom prepares for a walk from start, a directory relative to the
// root: .git/info/exclude and the files of start and every directory
// above it apply.
func (t *Tools) walkFrom(start string) *walk {
	start = path.Clean(start)
	rules := t.ignoreIn(nil, ".", t.readRules(".git/info/exclude")...)
	if start != "." {
		dir := "."
		for _, part := range strings.Split(start, "/") {
			dir = path.Join(dir, part)
			rules = t.ignoreIn(rules, dir)
		}
	}
	return &walk{t: t, start: start, dirs: map[string]*ignore{start: rules}}
}

// skip reports whether the walk leaves name out: .git, node_modules and
// what the ignore files exclude. The directory the walk starts from is
// never left out: it was asked for by name.
func (w *walk) skip(name string, d fs.DirEntry) bool {
	if name == w.start {
		return false
	}
	// Neither holds project files, and either can use up the walk.
	if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
		return true
	}
	rules := w.dirs[path.Dir(name)]
	if rules.ignored(name, d.IsDir()) {
		return true
	}
	if d.IsDir() {
		w.dirs[name] = w.t.ignoreIn(rules, name)
	}
	return false
}
