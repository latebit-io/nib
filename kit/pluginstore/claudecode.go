package pluginstore

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/latebit-io/nib/kit/internal/filecap"
)

// maxClaudeList bounds Claude Code's list of plugins: a file nib does
// not own.
const maxClaudeList = 1 << 20

// ClaudePlugin is a plugin Claude Code installed for this person.
type ClaudePlugin struct {
	// Name and Marketplace are the two halves of the name Claude Code
	// knows it by.
	Name        string
	Marketplace string
	// Version is the one Claude Code has.
	Version string
	// Dir holds its files, in Claude Code's own store.
	Dir string
}

// Ref names the plugin as Claude Code does: <name>@<marketplace>.
func (p ClaudePlugin) Ref() string { return p.Name + "@" + p.Marketplace }

// ClaudePlugins lists the plugins Claude Code has installed for this
// person, by name. None, and no error, where Claude Code is not.
func ClaudePlugins() ([]ClaudePlugin, error) {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("pluginstore: resolve home dir: %w", err)
		}
		dir = filepath.Join(home, ".claude")
	}
	path := filepath.Join(dir, "plugins", "installed_plugins.json")
	type install struct {
		Path    string `json:"installPath"`
		Version string `json:"version"`
		Updated string `json:"lastUpdated"`
	}
	var file struct {
		Plugins map[string][]install `json:"plugins"`
	}
	if _, err := filecap.ReadJSON(path, maxClaudeList, "Claude Code's plugin list", &file); err != nil {
		return nil, fmt.Errorf("pluginstore: %w", err)
	}
	var out []ClaudePlugin
	for ref, installs := range file.Plugins {
		// Installed for several projects, the newest copy stands for it.
		installs = slices.DeleteFunc(installs, func(i install) bool {
			info, err := os.Stat(i.Path)
			return err != nil || !info.IsDir()
		})
		if len(installs) == 0 {
			continue
		}
		newest := slices.MaxFunc(installs, func(a, b install) int { return cmp.Compare(a.Updated, b.Updated) })
		name, market, _ := strings.Cut(ref, "@")
		out = append(out, ClaudePlugin{Name: name, Marketplace: market, Version: newest.Version, Dir: newest.Path})
	}
	slices.SortFunc(out, func(a, b ClaudePlugin) int { return cmp.Compare(a.Ref(), b.Ref()) })
	return out, nil
}

// findClaudePlugin returns the plugin of Claude Code that name means:
// its name, or <name>@<marketplace> where two marketplaces share one.
func findClaudePlugin(name string) (ClaudePlugin, bool, error) {
	plugins, err := ClaudePlugins()
	if err != nil {
		return ClaudePlugin{}, false, err
	}
	var found []ClaudePlugin
	for _, p := range plugins {
		if p.Ref() == name {
			return p, true, nil
		}
		if p.Name == name {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 0:
		return ClaudePlugin{}, false, nil
	case 1:
		return found[0], true, nil
	}
	refs := make([]string, len(found))
	for i, p := range found {
		refs[i] = p.Ref()
	}
	return ClaudePlugin{}, false, fmt.Errorf("pluginstore: Claude Code has %s more than once; name one of %s", name, strings.Join(refs, ", "))
}

// InstallSource reads the word `install` was given: a source as
// [ParseSource] reads it, or else a plugin Claude Code has installed.
func InstallSource(word string) (Source, error) {
	src, err := ParseSource(word)
	if err == nil {
		return src, nil
	}
	p, ok, findErr := findClaudePlugin(word)
	switch {
	case findErr != nil:
		return Source{}, findErr
	case !ok:
		return Source{}, fmt.Errorf("%w; Claude Code has no plugin of that name either", err)
	}
	return Source{Type: SourceClaudeCode, Plugin: p.Ref()}, nil
}
