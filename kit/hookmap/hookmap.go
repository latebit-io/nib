package hookmap

import (
	"strings"

	"github.com/latebit-io/nib/kit/hookspec"
)

// pairs maps nib builtin tool names to Claude Code's.
var pairs = []struct{ nib, cc string }{
	{"write_file", "Write"}, {"edit_file", "Edit"}, {"read_file", "Read"}, {"bash", "Bash"},
	{"glob", "Glob"}, {"search_project", "Grep"},
	{"list_dir", "LS"},
	// MultiEdit is the nearest Claude Code tool to apply_patch.
	{"apply_patch", "MultiEdit"},
	{"todo_write", "TodoWrite"},
}

// nibToCC and ccToNib index pairs in each direction.
var nibToCC, ccToNib = func() (forward, reverse map[string]string) {
	forward, reverse = map[string]string{}, map[string]string{}
	for _, p := range pairs {
		forward[p.nib] = p.cc
		reverse[strings.ToLower(p.cc)] = p.nib
	}
	return forward, reverse
}()

// CCName returns a nib tool's Claude Code alias.
func CCName(nibTool string) (cc string, ok bool) {
	cc, ok = nibToCC[strings.ToLower(nibTool)]
	return cc, ok
}

// NibName returns nib's name for a Claude Code tool.
func NibName(ccTool string) (nib string, ok bool) {
	nib, ok = ccToNib[strings.ToLower(ccTool)]
	return nib, ok
}

// Matches reports whether hook group g applies to nibTool.
func Matches(g hookspec.Group, nibTool string) bool {
	if g.Matches(nibTool) {
		return true
	}
	if cc, ok := CCName(nibTool); ok && g.Matches(cc) {
		return true
	}
	return false
}
