package contextfile

import (
	"path/filepath"

	"github.com/latebit-io/nib/kit"
)

// Plugins lists files for a `--plugins` manifest.
func Plugins(root string, files []File) []kit.Plugin {
	out := make([]kit.Plugin, 0, len(files))
	for _, f := range files {
		name, err := filepath.Rel(root, f.Path)
		if err != nil || !filepath.IsLocal(name) {
			name = filepath.Base(f.Path) // a file not under root gets its base name
		}
		out = append(out, kit.Plugin{
			Kind:        kit.KindContext,
			Name:        filepath.ToSlash(name),
			Description: "project instructions, injected into the system prompt",
			Source:      f.Path,
		})
	}
	return out
}
