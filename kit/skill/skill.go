// Package skill adapts SKILL.md instruction bundles into [agent.Tool] values.
package skill

import (
	"strings"

	"github.com/latebit-io/nib/kit/toolperm"
)

// Source identifies which layer a skill was loaded from.
type Source string

const (
	// SourceProject is a skill under <projectRoot>/.project/skills.
	SourceProject Source = "project"
	// SourceGlobal is a skill under the user-global skills directory.
	SourceGlobal Source = "global"
	// SourcePlugin is a skill imported from a managed plugin.
	SourcePlugin Source = "plugin"
)

// Skill is a parsed SKILL.md: metadata and instruction body.
type Skill struct {
	// Name is the skill identifier, lowercased.
	Name string
	// Description is the one-line summary the model matches against.
	Description string
	// Body is the instruction text returned on invocation.
	Body string
	// AllowedTools is the frontmatter `allowed-tools` list.
	AllowedTools []string
	// DisallowedTools is the frontmatter `disallowed-tools` list.
	DisallowedTools []string
	// Path is the source SKILL.md path, kept for diagnostics.
	Path string
	// Dir is the skill's real directory: absolute, symlinks resolved.
	Dir string
	// Source is the layer this skill was loaded from.
	Source Source
	// PluginID identifies the managed plugin the skill came from.
	PluginID string
	// Context selects how the skill runs.
	Context string
	// Agent optionally names a subagent type to fork into.
	Agent string
}

// IsFork reports whether s runs as a child agent.
func (s Skill) IsFork() bool { return strings.EqualFold(strings.TrimSpace(s.Context), "fork") }

// Merge deduplicates skills by name across precedence layers.
func Merge(layers ...[]Skill) (winners, shadowed []Skill) {
	seen := make(map[string]bool)
	for _, layer := range layers {
		for _, s := range layer {
			if seen[s.Name] {
				shadowed = append(shadowed, s)
				continue
			}
			seen[s.Name] = true
			winners = append(winners, s)
		}
	}
	return winners, shadowed
}

// shellTools are the allowed-tools tokens that request shell execution.
var shellTools = map[string]bool{
	"bash":    true,
	"sh":      true,
	"shell":   true,
	"cmd":     true,
	"exec":    true,
	"execute": true,
}

// tokenize lowercases s and splits it into alphanumeric runs.
func tokenize(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
}

// NeedsShell reports whether allowed-tools requests shell execution.
func (s Skill) NeedsShell() bool {
	for _, t := range s.AllowedTools {
		for _, tok := range tokenize(t) {
			if shellTools[tok] {
				return true
			}
		}
	}
	return false
}

// Permissions compiles the skill's tool grants into a [toolperm.Matcher].
func (s Skill) Permissions() *toolperm.Matcher {
	allow, aerr := toolperm.ParseField(s.AllowedTools)
	deny, derr := toolperm.ParseField(s.DisallowedTools)
	if aerr != nil || derr != nil {
		return toolperm.DenyAll()
	}
	return toolperm.New(allow, deny)
}
