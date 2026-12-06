package skill

import "github.com/latebit-io/nib/kit"

// Plugins renders a [Discover] Result into kit.Plugin entries.
func Plugins(r Result) []kit.Plugin {
	out := make([]kit.Plugin, 0, len(r.Loaded)+len(r.Skipped)+len(r.Shadowed)+len(r.Refused))
	for _, s := range r.Loaded {
		out = append(out, kit.Plugin{
			Kind:        kit.KindTool,
			Name:        ToolNamePrefix + s.Name,
			Description: s.Description,
			Source:      string(s.Source),
		})
	}
	for _, s := range r.Skipped {
		out = append(out, kit.Plugin{
			Kind:        kit.KindTool,
			Name:        ToolNamePrefix + s.Name,
			Description: "refused — plugin shell/fork skill from an untrusted plugin (run /plugin trust)",
			Source:      string(s.Source),
		})
	}
	for _, s := range r.Shadowed {
		out = append(out, kit.Plugin{
			Kind:        kit.KindTool,
			Name:        ToolNamePrefix + s.Name,
			Description: "shadowed by a higher-precedence skill of the same name",
			Source:      string(s.Source),
		})
	}
	for _, s := range r.Refused {
		out = append(out, kit.Plugin{
			Kind:        kit.KindTool,
			Name:        ToolNamePrefix + s.Name,
			Description: "refused: the skill directory links outside the project",
			Source:      string(s.Source),
		})
	}
	return out
}
