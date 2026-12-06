package pluginstore

import (
	"regexp"
	"slices"
	"strings"

	"github.com/latebit-io/nib/ai/brand"
)

// varRef matches ${NAME} or ${user_config.key}, capturing the name.
var varRef = regexp.MustCompile(`\$\{([A-Za-z0-9_.]+)\}`)

// Vars holds values substituted into plugin strings at import.
type Vars struct {
	// PluginRoot is the installed plugin tree's absolute path.
	PluginRoot string
	// PluginData is the plugin data directory's absolute path.
	PluginData string
	// ProjectDir is the absolute project root (${CLAUDE_PROJECT_DIR}).
	ProjectDir string
}

// lookup returns name's frozen value, and false when unknown.
func (v Vars) lookup(name string) (string, bool) {
	bare, ok := strings.CutPrefix(name, "CLAUDE_")
	if !ok {
		if bare, ok = strings.CutPrefix(name, brand.EnvPrefix); !ok {
			return "", false
		}
	}
	switch bare {
	case "PLUGIN_ROOT":
		return v.PluginRoot, v.PluginRoot != ""
	case "PLUGIN_DATA":
		return v.PluginData, v.PluginData != ""
	case "PROJECT_DIR":
		return v.ProjectDir, v.ProjectDir != ""
	default:
		return "", false
	}
}

// expandVars expands known ${...} references and lists the rest.
func expandVars(s string, v Vars) (out string, unresolved []string) {
	seen := map[string]struct{}{}
	out = varRef.ReplaceAllStringFunc(s, func(match string) string {
		name := varRef.FindStringSubmatch(match)[1]
		if val, ok := v.lookup(name); ok {
			return val
		}
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			unresolved = append(unresolved, name)
		}
		return match
	})
	// Stable order for deterministic reports/tests.
	slices.Sort(unresolved)
	return out, unresolved
}
