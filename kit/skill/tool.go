package skill

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	upagent "github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit/dyncontext"
	"github.com/latebit-io/nib/kit/internal/userconfig"
	"github.com/latebit-io/nib/kit/toolperm"
)

// ToolNamePrefix namespaces skill tool names.
const ToolNamePrefix = "skill_"

// skillTool adapts a [Skill] into an [agent.Tool].
type skillTool struct {
	def    llm.ToolDef
	skill  Skill
	perm   *toolperm.Matcher
	runner dyncontext.Runner
}

// Definition returns the description and an optional file argument.
func (t skillTool) Definition() llm.ToolDef { return t.def }

// Execute returns the body, or a requested bundled file.
func (t skillTool) Execute(ctx context.Context, call llm.ToolCall) upagent.ToolResult {
	args, err := llm.DecodeArguments[resourceArgs](t.def.Function.Parameters, call.Function.Arguments)
	if err != nil {
		return upagent.ToolResult{Content: err.Error(), IsError: true}
	}
	if args.File != "" {
		content, err := t.skill.ReadResource(args.File)
		if err != nil {
			return upagent.ToolResult{Content: "cannot read bundled file: " + err.Error(), IsError: true}
		}
		return upagent.ToolResult{Content: content}
	}
	body := t.skill.Body
	if dyncontext.HasDirectives(body) {
		body = dyncontext.Expand(ctx, body, t.perm, t.runner)
	}
	return upagent.ToolResult{Content: body + t.skill.ResourceNote(t.def.Function.Name)}
}

// BindShell implements [kit.ShellBinder]: a copy running directives through r.
func (t skillTool) BindShell(r dyncontext.Runner) upagent.Tool {
	t.runner = r
	return t
}

// adaptTool builds s's tool, its matcher and default runner.
func adaptTool(s Skill) skillTool {
	return skillTool{
		def: llm.ToolDef{
			Type: "function",
			Function: llm.FunctionDef{
				Name:        ToolNamePrefix + s.Name,
				Description: s.Description,
				Parameters: llm.FunctionParams{
					Type: "object",
					Properties: map[string]llm.FunctionParam{"file": {
						Type:        "string",
						Description: "Bundled file to read instead of the instructions, as listed after them. Omit to load the skill.",
					}},
				},
			},
		},
		skill:  s,
		perm:   s.Permissions(),
		runner: dyncontext.NewShellRunner(0),
	}
}

// ProjectDir returns the project-local skills directory,
// <projectRoot>/.project/skills.
func ProjectDir(projectRoot string) string {
	return filepath.Join(projectRoot, ".project", "skills")
}

// sharedDir is the skills directory Agent Skills clients share.
var sharedDir = filepath.Join(".agents", "skills")

// SharedProjectDir returns the cross-client project skills directory, <projectRoot>/.agents/skills.
func SharedProjectDir(projectRoot string) string {
	return filepath.Join(projectRoot, sharedDir)
}

// SharedGlobalDir returns the cross-client user skills directory, ~/.agents/skills.
func SharedGlobalDir() (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		slog.Warn("skill: cannot resolve home dir; skipping ~/.agents/skills", "err", err)
		return "", false
	}
	return filepath.Join(home, sharedDir), true
}

// EnvGlobalDir overrides the user-global skills directory when set non-empty.
const EnvGlobalDir = brand.EnvPrefix + "GLOBAL_SKILLS_DIR"

// GlobalDir returns the user-global skills directory and true.
func GlobalDir() (string, bool) {
	dir, err := userconfig.PathOr(EnvGlobalDir, "skills")
	if err != nil {
		slog.Warn("skill: skipping the global skills layer", "err", err)
		return "", false
	}
	return dir, true
}

// Result is the outcome of [Discover].
type Result struct {
	// Tools are the agent-compatible adapters for supported skills.
	Tools []upagent.Tool
	// Loaded are the skills adapted into Tools, parallel to Tools.
	Loaded []Skill
	// Skipped are the shell/fork skills of untrusted plugins, refused.
	Skipped []Skill
	// Shadowed are skills hidden by a higher-precedence same-name skill.
	Shadowed []Skill
	// Refused are project skills whose link leaves the project.
	Refused []Skill
	// Forking are skills with `context: fork`.
	Forking []Skill
}

// Discover loads, merges and adapts project and user skills.
func Discover(projectRoot string) (Result, error) {
	return DiscoverWithPlugins(projectRoot, nil, nil)
}

// PluginSkillSource pairs a plugin's skills directory with its id.
type PluginSkillSource struct {
	// ID is the managed-plugin id (stamped onto each loaded skill).
	ID string
	// Dir is the converted skills root (<converted>/skills).
	Dir string
}

// TrustFunc reports whether a managed plugin may run shell.
type TrustFunc func(pluginID string) bool

// DiscoverWithPlugins extends [Discover] with skills imported from managed plugins.
func DiscoverWithPlugins(projectRoot string, pluginSkills []PluginSkillSource, trusted TrustFunc) (Result, error) {
	var errs []error

	// Within a scope nib's directory comes first and wins clashes.
	var globalDirs []string
	if dir, ok := GlobalDir(); ok {
		globalDirs = append(globalDirs, dir)
	}
	if dir, ok := SharedGlobalDir(); ok {
		globalDirs = append(globalDirs, dir)
	}
	load := func(source Source, dirs ...string) []Skill {
		var layer []Skill
		for _, dir := range dirs {
			ss, err := Load(dir, source)
			if err != nil {
				errs = append(errs, err)
			}
			layer = append(layer, ss...)
		}
		return layer
	}
	project := load(SourceProject, ProjectDir(projectRoot), SharedProjectDir(projectRoot))
	// Project skill links leaving the project are refused.
	var res Result
	root, rootErr := realDir(projectRoot)
	project = slices.DeleteFunc(project, func(s Skill) bool {
		rel, err := filepath.Rel(root, s.Dir)
		if rootErr == nil && err == nil && filepath.IsLocal(rel) {
			return false
		}
		res.Refused = append(res.Refused, s)
		slog.Warn("skill: refused project skill linked outside the project",
			"skill", s.Name, "path", s.Path, "target", s.Dir)
		return true
	})
	global := load(SourceGlobal, globalDirs...)

	var plugin []Skill
	for _, src := range pluginSkills {
		// A source with an empty id is skipped.
		if src.ID == "" {
			slog.Warn("skill: skipping plugin skills source with empty id", "dir", src.Dir)
			continue
		}
		ps, perr := Load(src.Dir, SourcePlugin)
		if perr != nil {
			errs = append(errs, perr)
		}
		for i := range ps {
			ps[i].PluginID = src.ID // stamp provenance for the trust gate
		}
		plugin = append(plugin, ps...)
	}

	// Precedence high→low: project, global, plugin.
	winners, shadowed := Merge(project, global, plugin)

	res.Shadowed = shadowed
	for _, s := range shadowed {
		slog.Info("skill: shadowed by higher-precedence skill",
			"skill", s.Name, "source", s.Source, "path", s.Path)
	}
	for _, s := range winners {
		// Fork skills go to Forking; untrusted plugins' are skipped.
		if s.IsFork() {
			if s.Source == SourcePlugin && !shellTrusted(s, trusted) {
				res.Skipped = append(res.Skipped, s)
				slog.Warn("skill: refused untrusted plugin fork skill (run /plugin trust to enable)",
					"skill", s.Name, "plugin", s.PluginID, "path", s.Path)
				continue
			}
			res.Forking = append(res.Forking, s)
			continue
		}
		if s.NeedsShell() && s.Source == SourcePlugin && !shellTrusted(s, trusted) {
			res.Skipped = append(res.Skipped, s)
			slog.Warn("skill: refused untrusted plugin shell skill (run /plugin trust to enable)",
				"skill", s.Name, "plugin", s.PluginID,
				"path", s.Path, "allowed_tools", s.AllowedTools)
			continue
		}
		res.Tools = append(res.Tools, adaptTool(s))
		res.Loaded = append(res.Loaded, s)
	}

	if len(errs) > 0 {
		return res, fmt.Errorf("load skills: %w", errors.Join(errs...))
	}
	return res, nil
}

// shellTrusted reports whether s's plugin is identified and trusted.
func shellTrusted(s Skill, trusted TrustFunc) bool {
	return s.Source == SourcePlugin && s.PluginID != "" && trusted != nil && trusted(s.PluginID)
}
