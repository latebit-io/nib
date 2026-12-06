package kit

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/latebit-io/nib/kit/command"
)

// Plugin describes one kit-composable artifact for the `--plugins` manifest.
type Plugin struct {
	// Kind classifies the artifact for grouped rendering.
	Kind PluginKind

	// Name is the canonical short identifier.
	Name string

	// Description is the one-line summary renderers show verbatim.
	Description string

	// Version is the artifact's version, when known.
	Version string

	// Source is a free-form origin pointer.
	Source string
}

// PluginKind classifies a [Plugin] for grouped rendering.
type PluginKind string

const (
	// KindTool tags an artifact backing the kit.Tool port.
	KindTool PluginKind = "tool"
	// KindCommand tags an artifact backing the command.Command port.
	KindCommand PluginKind = "command"
	// KindProvider tags an LLM provider.
	KindProvider PluginKind = "provider"
	// KindStore tags a host's memory store.
	KindStore PluginKind = "store"
	// KindContext tags text injected into the system prompt.
	KindContext PluginKind = "context"
	// KindExtension tags an extension a session can switch.
	KindExtension PluginKind = "extension"
	// KindPlugin tags an installed plugin.
	KindPlugin PluginKind = "plugin"
	// KindAgent tags a subagent the model can delegate to.
	KindAgent PluginKind = "agent"
)

// Described lets an artifact override its default metadata.
type Described interface {
	// Describe returns the Plugin metadata for this artifact.
	Describe() Plugin
}

// DescribeTool returns the [Plugin] metadata for a [Tool].
func DescribeTool(t Tool) Plugin {
	if d, ok := t.(Described); ok {
		p := d.Describe()
		p.Kind = KindTool
		return p
	}
	def := t.Definition().Function
	return Plugin{
		Kind:        KindTool,
		Name:        def.Name,
		Description: firstSentence(def.Description),
		Source:      "builtin",
	}
}

// firstSentence returns the first sentence or line, whichever ends sooner.
func firstSentence(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	rest := s
	for {
		i := strings.IndexByte(rest, '.')
		if i < 0 {
			return s
		}
		end := len(s) - len(rest) + i + 1
		if end == len(s) || strings.IndexByte(" \n\t", s[end]) >= 0 {
			return s[:end]
		}
		rest = rest[i+1:]
	}
}

// DescribeCommand returns the [Plugin] metadata for a slash [command.Command].
func DescribeCommand(c command.Command) Plugin {
	if d, ok := c.(Described); ok {
		p := d.Describe()
		p.Kind = KindCommand
		return p
	}
	def := c.Definition()
	return Plugin{
		Kind:        KindCommand,
		Name:        def.Name,
		Description: def.Description,
		Source:      commandSource(def.Source),
	}
}

// commandSource renders a [command.Source] as a Plugin Source string.
func commandSource(s command.Source) string {
	kind := s.Kind.String()
	if s.Path == "" {
		return kind
	}
	return kind + ":" + s.Path
}

// RenderPlugins returns a line-parseable summary grouped by kind.
func RenderPlugins(plugins []Plugin) string {
	var b strings.Builder
	groups := groupPlugins(plugins)

	first := true
	for _, kind := range pluginKindOrder {
		group := groups[kind]
		if len(group) == 0 {
			continue
		}
		if !first {
			b.WriteByte('\n')
		}
		first = false

		fmt.Fprintf(&b, "%s (%d)\n", strings.ToUpper(string(kind)), len(group))

		nameWidth := groupNameWidth(group)
		for _, p := range group {
			fmt.Fprintf(&b, "  %-*s  %s", nameWidth, displayName(p), p.Description)
			if p.Source != "" && p.Source != "builtin" {
				fmt.Fprintf(&b, " [%s]", p.Source)
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// pluginKindOrder is the group order [RenderPlugins] emits.
var pluginKindOrder = []PluginKind{
	KindProvider,
	KindStore,
	KindContext,
	KindPlugin,
	KindExtension,
	KindAgent,
	KindTool,
	KindCommand,
}

// groupPlugins groups plugins by Kind, each sorted by Name.
func groupPlugins(plugins []Plugin) map[PluginKind][]Plugin {
	groups := make(map[PluginKind][]Plugin, len(pluginKindOrder))
	for _, p := range plugins {
		groups[p.Kind] = append(groups[p.Kind], p)
	}
	for kind := range groups {
		g := groups[kind]
		slices.SortFunc(g, func(a, b Plugin) int { return strings.Compare(a.Name, b.Name) })
		groups[kind] = g
	}
	return groups
}

// groupNameWidth returns a group's name-column width, capped at 24.
func groupNameWidth(group []Plugin) int {
	const maxNameWidth = 24
	width := 0
	for _, p := range group {
		// Rune count, matching how fmt's %-*s pads.
		width = max(width, utf8.RuneCountInString(displayName(p)))
	}
	if width > maxNameWidth {
		return maxNameWidth
	}
	return width
}

// displayName renders Name or Name@Version, slash-prefixed for commands.
func displayName(p Plugin) string {
	name := p.Name
	if p.Kind == KindCommand && !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	if p.Version != "" {
		name += "@" + p.Version
	}
	return name
}
