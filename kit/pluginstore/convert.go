package pluginstore

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/latebit-io/nib/kit/agentdef"
	"github.com/latebit-io/nib/kit/frontmatter"
	"github.com/latebit-io/nib/kit/hookspec"
	"github.com/latebit-io/nib/kit/lsp"
	"github.com/latebit-io/nib/kit/toolperm"
	"gopkg.in/yaml.v3"
)

// ConvertReport summarizes what a CC→nib conversion produced and, just
// as importantly, what it could not yet honor. The unsupported list is
// the honest record that keeps import from silently dropping capability:
// each entry names a component and why nib cannot run it at this
// milestone.
type ConvertReport struct {
	// Commands are the converted command names (namespaced).
	Commands []string
	// Skills are the converted skill names (namespaced).
	Skills []string
	// Agents are the converted subagent definition names (namespaced).
	Agents []string
	// Hooks are the lifecycle events that have at least one runnable
	// (command) hook in the converted config.
	Hooks []string
	// MCPServers are the converted MCP server names.
	MCPServers []string
	// LSPServers are the converted language server names.
	LSPServers []string
	// OutputStyles are the converted output style names.
	OutputStyles []string
	// Unsupported lists components/fields not yet honored.
	Unsupported []Unsupported
}

// Unsupported is one component or feature the converter recognized but
// could not translate at this milestone.
type Unsupported struct {
	// Kind classifies the gap (e.g. "agent", "hooks", "skill-shell",
	// "mcp-transport", "var").
	Kind string
	// Name identifies the specific item (component name, var, …).
	Name string
	// Reason is a short human explanation, typically naming the
	// milestone that will close the gap.
	Reason string
}

// add appends an unsupported entry.
func (r *ConvertReport) add(kind, name, reason string) {
	r.Unsupported = append(r.Unsupported, Unsupported{Kind: kind, Name: name, Reason: reason})
}

// Convert reads the raw CC plugin tree at src (default component
// locations) and writes nib-native artifacts into dst, returning a
// report. It is pure file transformation: no network, no execution.
//
// M1 converts commands, prompt-only skills, and stdio MCP servers.
// Agents, hooks, shell-bearing skills, and non-stdio MCP transports are
// recorded in the report's Unsupported list for the milestone that will
// handle them, not silently dropped.
func Convert(src, dst string, m Manifest, vars Vars) (ConvertReport, error) {
	var report ConvertReport
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return report, fmt.Errorf("pluginstore: create converted dir: %w", err)
	}
	declared, err := manifestComponents(src)
	if err != nil {
		return report, err
	}
	if err := convertMCP(src, dst, declared["mcpServers"], vars, &report); err != nil {
		return report, err
	}
	if err := convertCommands(src, dst, m.Name, declared["commands"], vars, &report); err != nil {
		return report, err
	}
	if err := convertSkills(src, dst, m.Name, declared["skills"], vars, &report); err != nil {
		return report, err
	}
	if err := convertAgents(src, dst, m.Name, declared["agents"], vars, &report); err != nil {
		return report, err
	}
	if err := convertHooks(src, dst, declared["hooks"], vars, &report); err != nil {
		return report, err
	}
	if err := convertLSP(src, dst, declared["lspServers"], vars, &report); err != nil {
		return report, err
	}
	if err := convertStyles(src, dst, m.Name, declared["outputStyles"], vars, &report); err != nil {
		return report, err
	}
	slices.Sort(report.Commands)
	slices.Sort(report.Skills)
	slices.Sort(report.Agents)
	slices.Sort(report.Hooks)
	slices.Sort(report.MCPServers)
	slices.Sort(report.LSPServers)
	slices.Sort(report.OutputStyles)
	return report, nil
}

// --- MCP ---

// mcpServer is one server definition, as a plugin writes it and as nib's
// MCP config reads it. OAuth is passed through as written.
type mcpServer struct {
	Type    string            `json:"type,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	OAuth   json.RawMessage   `json:"oauth,omitempty"`
	// Cwd is read to be reported: nib starts a server in the project.
	Cwd string `json:"cwd,omitempty"`
}

type mcpFileOut struct {
	Servers map[string]mcpServer `json:"mcpServers"`
}

// convertMCP merges the plugin's server definitions (.mcp.json, then the
// manifest's, a later name replacing an earlier), freezes import-time
// variables and writes <dst>/.mcp.json for nib's own MCP config to read.
func convertMCP(src, dst string, declared json.RawMessage, vars Vars, report *ConvertReport) error {
	sources, err := configSources(src, "mcp", ".mcp.json", declared, report)
	if err != nil {
		return err
	}
	merged := map[string]json.RawMessage{}
	for _, source := range sources {
		var servers map[string]json.RawMessage
		if err := json.Unmarshal(source.data, &servers); err != nil {
			return fmt.Errorf("pluginstore: parse %s: %w", source.name, err)
		}
		// A file may hold the servers under "mcpServers" or by themselves.
		if wrapped, ok := servers["mcpServers"]; ok && !source.inline {
			servers = nil
			if err := json.Unmarshal(wrapped, &servers); err != nil {
				return fmt.Errorf("pluginstore: parse %s: %w", source.name, err)
			}
		}
		maps.Copy(merged, servers)
	}

	out := mcpFileOut{Servers: map[string]mcpServer{}}
	for name, raw := range merged {
		var s mcpServer
		if err := json.Unmarshal(raw, &s); err != nil {
			return fmt.Errorf("pluginstore: parse mcp server %q: %w", name, err)
		}
		if strings.EqualFold(s.Type, "sse") {
			report.add("mcp-transport", name, "the HTTP+SSE transport is not supported")
			continue
		}
		if s.Cwd != "" {
			report.add("mcp-cwd", name, "cwd field ignored")
			s.Cwd = ""
		}
		expand := func(v string) string { return report.expand(v, vars) }
		s.Command, s.URL = expand(s.Command), expand(s.URL)
		for i, arg := range s.Args {
			s.Args[i] = expand(arg)
		}
		for _, values := range []map[string]string{s.Env, s.Headers} {
			for k, v := range values {
				values[k] = expand(v)
			}
		}
		out.Servers[name] = s
		report.MCPServers = append(report.MCPServers, name)
	}
	if len(out.Servers) == 0 {
		return nil
	}
	body, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return fmt.Errorf("pluginstore: marshal mcp: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dst, ".mcp.json"), body, 0o644); err != nil {
		return fmt.Errorf("pluginstore: write converted mcp: %w", err)
	}
	return nil
}

// --- output styles ---

// StyleMeta is the frontmatter of a converted output style.
type StyleMeta struct {
	// Name is the style's name, with its plugin's before it.
	Name string `yaml:"name"`
	// Description says what the style does to answers.
	Description string `yaml:"description,omitempty"`
	// Forced asks for the style whenever the plugin is on (Claude Code's
	// force-for-plugin). A host honours it only for a trusted plugin.
	Forced bool `yaml:"forced,omitempty"`
}

// convertStyles copies the plugin's output styles (output-styles/, or
// the paths its manifest declares in its stead) to <dst>/output-styles,
// each named for the plugin.
func convertStyles(src, dst, pluginName string, declared json.RawMessage, vars Vars, report *ConvertReport) error {
	files, err := markdownFiles(componentPaths(src, "output-styles", declared, false, report))
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, md := range files {
		file := filepath.Base(md.path)
		data, err := os.ReadFile(md.path)
		if err != nil {
			return fmt.Errorf("pluginstore: read output style %s: %w", file, err)
		}
		fm := map[string]any{}
		body, err := frontmatter.Split(data, &fm)
		if err != nil {
			report.add("output-style", file, "malformed frontmatter; skipped")
			continue
		}
		name := namespacedName(pluginName, cmp.Or(stringField(fm, "name"), strings.TrimSuffix(file, ".md")))
		if name == "" || seen[name] || strings.TrimSpace(body) == "" {
			report.add("output-style", file, "no usable name or no instructions, or the name is taken; skipped")
			continue
		}
		seen[name] = true
		forced, _ := fm["force-for-plugin"].(bool) // absent or not a boolean: not forced
		text := report.expand(body, vars)
		meta := StyleMeta{Name: name, Description: stringField(fm, "description"), Forced: forced}
		if err := writeMarkdown(filepath.Join(dst, "output-styles", name+".md"), meta, text); err != nil {
			return err
		}
		report.OutputStyles = append(report.OutputStyles, name)
	}
	return nil
}

// --- language servers ---

// convertLSP merges the plugin's language servers (.lsp.json, then the
// manifest's) and writes them as <dst>/.lsp.json, one entry for each
// language a server serves. Options nib's client has not are reported.
func convertLSP(src, dst string, declared json.RawMessage, vars Vars, report *ConvertReport) error {
	sources, err := configSources(src, "lsp", ".lsp.json", declared, report)
	if err != nil {
		return err
	}
	type server struct {
		Command   string            `json:"command"`
		Args      []string          `json:"args"`
		Languages map[string]string `json:"extensionToLanguage"`
		Env       map[string]string `json:"env"`
		Init      json.RawMessage   `json:"initializationOptions"`
		Settings  json.RawMessage   `json:"settings"`
	}
	merged := map[string]server{}
	for _, source := range sources {
		var servers map[string]server
		if err := json.Unmarshal(source.data, &servers); err != nil {
			report.add("lsp", source.name, "malformed; skipped: "+err.Error())
			continue
		}
		maps.Copy(merged, servers)
	}
	out := map[string]lsp.Server{}
	for _, name := range slices.Sorted(maps.Keys(merged)) {
		s := merged[name]
		if s.Command == "" || len(s.Languages) == 0 {
			report.add("lsp", name, "needs a command and an extensionToLanguage; skipped")
			continue
		}
		if len(s.Env) > 0 || len(s.Init) > 0 || len(s.Settings) > 0 {
			report.add("lsp-options", name, "env, initializationOptions and settings are not passed to the server")
		}
		command := report.expand(s.Command, vars)
		args := make([]string, len(s.Args))
		for i, arg := range s.Args {
			args[i] = report.expand(arg, vars)
		}
		for _, ext := range slices.Sorted(maps.Keys(s.Languages)) {
			lang := s.Languages[ext]
			entry := out[lang]
			// One language from two servers: the first by name keeps it.
			if entry.Command != "" && (entry.Command != command || !slices.Equal(entry.Args, args)) {
				report.add("lsp", name, fmt.Sprintf("language %s is already served; %s left out", lang, ext))
				continue
			}
			entry.Command, entry.Args = command, args
			entry.Extensions = append(entry.Extensions, ext)
			out[lang] = entry
		}
		report.LSPServers = append(report.LSPServers, name)
	}
	if len(out) == 0 {
		return nil
	}
	body, err := json.MarshalIndent(map[string]any{"servers": out}, "", "  ")
	if err != nil {
		return fmt.Errorf("pluginstore: marshal lsp: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dst, ".lsp.json"), body, 0o644); err != nil {
		return fmt.Errorf("pluginstore: write converted lsp: %w", err)
	}
	return nil
}

// --- commands ---

type nibCommandMeta struct {
	Name string `yaml:"name"`
	// OptionalAliases holds the name the plugin gave the command, which
	// its own prompts use: it answers to that while nothing else does.
	OptionalAliases []string `yaml:"optional-aliases,omitempty"`
	Description     string   `yaml:"description,omitempty"`
	AllowedTools    []string `yaml:"allowed-tools,omitempty"`
	DisallowedTools []string `yaml:"disallowed-tools,omitempty"`
}

// convertCommands translates <src>/commands/*.md into nib command files
// under <dst>/commands/, namespacing each command name with the plugin
// name. CC and nib share the $ARGUMENTS/$1 substitution syntax, so only
// the frontmatter is rewritten; import-time vars in the body are frozen.
func convertCommands(src, dst, pluginName string, declared json.RawMessage, vars Vars, report *ConvertReport) error {
	inputs, err := commandInputs(src, declared, report)
	if err != nil {
		return err
	}
	outDir := filepath.Join(dst, "commands")
	seen := map[string]string{} // namespaced name → source filename
	for _, in := range inputs {
		file := in.label
		fm := map[string]any{}
		body, err := frontmatter.Split(in.data, &fm)
		if err != nil {
			report.add("command", file, "malformed frontmatter; skipped")
			continue
		}
		// What a manifest's entry sets stands over the file's own.
		if in.description != "" {
			fm["description"] = in.description
		}
		if in.allowed != nil {
			fm["allowed-tools"] = in.allowed
		}
		base := in.base
		if n, ok := fm["name"].(string); ok && n != "" && !in.named {
			base = in.within + n
		}
		name := namespacedName(pluginName, base)
		if name == "" {
			report.add("command", file, "could not derive a valid name; skipped")
			continue
		}
		if prev, dup := seen[name]; dup {
			report.add("command", file, fmt.Sprintf("name %q collides with %s after sanitization; skipped", name, prev))
			continue
		}
		seen[name] = file

		allow, deny, gErr := parseGrants(fm)
		if gErr != nil {
			report.add("command", file, "malformed tool grant; skipped: "+gErr.Error())
			continue
		}
		if toolperm.AnyShell(allow) {
			report.add("command-tools", name, "carries shell grants; per-command enforcement lands at M2")
		}
		expBody, un := expandVars(body, vars)
		noteVars(report, un)

		meta := nibCommandMeta{
			Name:            name,
			OptionalAliases: bareName(base, name),
			Description:     stringField(fm, "description"),
			AllowedTools:    toolperm.Strings(allow),
			DisallowedTools: toolperm.Strings(deny),
		}
		if err := writeMarkdown(filepath.Join(outDir, name+".md"), meta, expBody); err != nil {
			return err
		}
		report.Commands = append(report.Commands, name)
	}
	return nil
}

// commandInput is one command before conversion: its markdown, the name
// it gets after the plugin's, and what a manifest's entry sets for it.
type commandInput struct {
	label  string // what the report calls it
	base   string
	within string // the directory part of base, kept when the file names itself
	named  bool   // the manifest named it: the file's own name does not count
	data   []byte

	description string
	allowed     []any // nil when the entry sets none
}

// commandInputs returns a plugin's commands: the .md files of commands/
// or of the paths its manifest declares, or, when the manifest declares a
// map, one for each entry, from the file it sources or its own content.
func commandInputs(src string, declared json.RawMessage, report *ConvertReport) ([]commandInput, error) {
	var entries map[string]struct {
		Source       string `json:"source"`
		Content      string `json:"content"`
		Description  string `json:"description"`
		AllowedTools []any  `json:"allowedTools"`
	}
	if len(declared) == 0 || json.Unmarshal(declared, &entries) != nil {
		files, err := markdownFiles(componentPaths(src, "commands", declared, false, report))
		if err != nil {
			return nil, err
		}
		inputs := make([]commandInput, 0, len(files))
		for _, md := range files {
			data, err := os.ReadFile(md.path)
			if err != nil {
				return nil, fmt.Errorf("pluginstore: read command %s: %w", filepath.Base(md.path), err)
			}
			file := filepath.Base(md.path)
			inputs = append(inputs, commandInput{
				label: file, base: md.within + strings.TrimSuffix(file, ".md"), within: md.within, data: data,
			})
		}
		return inputs, nil
	}
	var inputs []commandInput
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		entry := entries[key]
		in := commandInput{label: key, base: key, named: true, description: entry.Description, allowed: entry.AllowedTools}
		switch {
		case (entry.Source == "") == (entry.Content == ""):
			report.add("command", key, "needs a source or a content, and not both; skipped")
			continue
		case entry.Content != "":
			in.data = []byte(entry.Content)
		default:
			full := pluginPath(src, "command", entry.Source, report)
			if full == "" {
				continue
			}
			data, err := os.ReadFile(full)
			if err != nil {
				return nil, fmt.Errorf("pluginstore: read command %s: %w", key, err)
			}
			in.data = data
		}
		inputs = append(inputs, in)
	}
	return inputs, nil
}

// --- skills ---

type nibSkillMeta struct {
	Name            string   `yaml:"name"`
	Description     string   `yaml:"description,omitempty"`
	AllowedTools    []string `yaml:"allowed-tools,omitempty"`
	DisallowedTools []string `yaml:"disallowed-tools,omitempty"`
	Context         string   `yaml:"context,omitempty"`
	Agent           string   `yaml:"agent,omitempty"`
}

// convertSkills translates <src>/skills/<n>/SKILL.md into nib skills
// under <dst>/skills/<ns>/. Every skill is copied whole (reference files
// included) with a namespaced, var-frozen SKILL.md; shell-bearing skills
// keep their grants and are noted in the report because the loader
// refuses them until the plugin is trusted.
func convertSkills(src, dst, pluginName string, declared json.RawMessage, vars Vars, report *ConvertReport) error {
	dirs, err := skillDirs(componentPaths(src, "skills", declared, true, report))
	if err != nil {
		return err
	}
	seen := map[string]string{} // namespaced name → source skill dir
	for _, skillSrc := range dirs {
		// A skill at the plugin's root is named for the plugin.
		file := filepath.Base(skillSrc)
		if skillSrc == src {
			file = pluginName
		}
		mdPath := filepath.Join(skillSrc, "SKILL.md")
		data, err := os.ReadFile(mdPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // not a skill dir
			}
			return fmt.Errorf("pluginstore: read skill %s: %w", file, err)
		}
		fm := map[string]any{}
		body, err := frontmatter.Split(data, &fm)
		if err != nil {
			report.add("skill", file, "malformed frontmatter; skipped")
			continue
		}
		base := file
		if n, ok := fm["name"].(string); ok && n != "" {
			base = n
		}
		name := namespacedName(pluginName, base)
		if name == "" {
			report.add("skill", file, "could not derive a valid name; skipped")
			continue
		}
		if prev, dup := seen[name]; dup {
			report.add("skill", file, fmt.Sprintf("name %q collides with %s after sanitization; skipped", name, prev))
			continue
		}
		seen[name] = file

		allow, deny, gErr := parseGrants(fm)
		if gErr != nil {
			report.add("skill", file, "malformed tool grant; skipped: "+gErr.Error())
			continue
		}
		// Normalize + validate `context` so the converted SKILL.md always
		// satisfies the loader (which accepts only ""/"fork"). An invalid
		// value would convert "successfully" then fail every later load.
		ctxMode := strings.ToLower(strings.TrimSpace(stringField(fm, "context")))
		if ctxMode != "" && ctxMode != "fork" {
			report.add("skill", file, fmt.Sprintf("invalid context %q; skipped", ctxMode))
			continue
		}
		// `agent:` references are not yet supported and the loader rejects
		// them; drop (and report) rather than emit an unloadable artifact.
		if strings.TrimSpace(stringField(fm, "agent")) != "" {
			report.add("skill", name, "agent: reference dropped (not yet supported)")
		}
		// Shell-bearing skills are converted WITH their grants preserved,
		// but the loader refuses them until the plugin is trusted. Note it
		// so the user knows the artifact exists but is inert until then.
		if toolperm.AnyShell(allow) {
			report.add("skill-shell", name, "shell grant carried; runs only once the plugin is trusted")
		}
		skillDst := filepath.Join(dst, "skills", name)
		if err := copyTree(skillSrc, skillDst); err != nil {
			return fmt.Errorf("pluginstore: copy skill %s: %w", name, err)
		}
		expBody, un := expandVars(body, vars)
		noteVars(report, un)
		meta := nibSkillMeta{
			Name:            name,
			Description:     stringField(fm, "description"),
			AllowedTools:    toolperm.Strings(allow),
			DisallowedTools: toolperm.Strings(deny),
			Context:         ctxMode, // normalized; agent dropped (unsupported)
		}
		if err := writeMarkdown(filepath.Join(skillDst, "SKILL.md"), meta, expBody); err != nil {
			return err
		}
		report.Skills = append(report.Skills, name)
	}
	return nil
}

// nibAgentMeta is the frontmatter emitted for a converted subagent
// definition. Mirrors the CC agent keys nib's loader reads.
type nibAgentMeta struct {
	Name            string   `yaml:"name"`
	Description     string   `yaml:"description,omitempty"`
	Tools           []string `yaml:"tools,omitempty"`
	DisallowedTools []string `yaml:"disallowedTools,omitempty"`
	Model           string   `yaml:"model,omitempty"`
	Effort          string   `yaml:"effort,omitempty"`
	MaxTurns        int      `yaml:"maxTurns,omitempty"`
	Skills          []string `yaml:"skills,omitempty"`
	Isolation       string   `yaml:"isolation,omitempty"`
}

// convertAgents translates <src>/agents/*.md into nib-native subagent
// definitions under <dst>/agents/, namespacing each name and preserving
// its grants/config. The definitions are inert until the subagent engine
// lands, but converting them now means a re-sync lights them up rather
// than requiring a re-import. A malformed definition is reported and
// skipped, not silently dropped.
func convertAgents(src, dst, pluginName string, declared json.RawMessage, vars Vars, report *ConvertReport) error {
	files, err := markdownFiles(componentPaths(src, "agents", declared, false, report))
	if err != nil {
		return err
	}
	seen := map[string]string{} // namespaced name → source filename
	for _, md := range files {
		path, file := md.path, filepath.Base(md.path)
		def, perr := agentdef.Parse(path, agentdef.SourcePlugin)
		if perr != nil {
			report.add("agent", file, "malformed agent definition; skipped: "+perr.Error())
			continue
		}
		name := namespacedName(pluginName, md.within+def.Name)
		if name == "" {
			report.add("agent", file, "could not derive a valid name; skipped")
			continue
		}
		if prev, dup := seen[name]; dup {
			report.add("agent", file, fmt.Sprintf("name %q collides with %s after sanitization; skipped", name, prev))
			continue
		}
		seen[name] = file
		prompt, un := expandVars(def.SystemPrompt, vars)
		noteVars(report, un)
		meta := nibAgentMeta{
			Name:            name,
			Description:     def.Description,
			Tools:           def.AllowedTools,
			DisallowedTools: def.DisallowedTools,
			Model:           def.Model,
			Effort:          def.Effort,
			MaxTurns:        def.MaxTurns,
			// The agent's preloaded skills are plugin-local; rewrite each
			// reference to the namespaced name the skill converter emitted,
			// so the future subagent loader binds to this plugin's skill
			// rather than missing it or matching another layer's skill.
			Skills:    namespaceRefs(pluginName, def.Skills),
			Isolation: string(def.Isolation),
		}
		if err := writeMarkdown(filepath.Join(dst, "agents", name+".md"), meta, prompt); err != nil {
			return err
		}
		report.Agents = append(report.Agents, name)
	}
	return nil
}

// convertHooks merges the plugin's hook configs ([configSources]), freezes
// import-time vars and writes the managed copy to <dst>/hooks/hooks.json.
// What cannot be used is reported, never dropped without a word.
func convertHooks(src, dst string, declared json.RawMessage, vars Vars, report *ConvertReport) error {
	sources, err := configSources(src, "hooks", "hooks/hooks.json", declared, report)
	if err != nil {
		return err
	}
	cfg := hookspec.Config{Hooks: map[hookspec.Event][]hookspec.Group{}}
	for _, s := range sources {
		data := s.data
		// In the manifest the events stand by themselves; a file wraps them.
		var events map[string]json.RawMessage
		if s.inline && json.Unmarshal(data, &events) == nil {
			if _, wrapped := events["hooks"]; !wrapped {
				data = append(append([]byte(`{"hooks":`), data...), '}')
			}
		}
		one, perr := hookspec.Parse(data)
		if perr != nil {
			report.add("hooks", s.name, "malformed; skipped: "+perr.Error())
			continue
		}
		for ev, groups := range one.Hooks {
			cfg.Hooks[ev] = append(cfg.Hooks[ev], groups...)
		}
	}
	if len(cfg.Hooks) == 0 {
		return nil
	}

	// Freeze import-time variables in command args and env values.
	for ev, groups := range cfg.Hooks {
		for gi := range groups {
			for hi := range groups[gi].Hooks {
				h := &groups[gi].Hooks[hi]
				for i, part := range h.Command.Parts {
					ex, un := expandVars(part, vars)
					noteVars(report, un)
					h.Command.Parts[i] = ex // Shell form preserved
				}
				for i, arg := range h.Args {
					ex, un := expandVars(arg, vars)
					noteVars(report, un)
					h.Args[i] = ex
				}
				for k, v := range h.Env {
					ev, un := expandVars(v, vars)
					noteVars(report, un)
					h.Env[k] = ev
				}
			}
		}
		if ev.Known() && eventHasRunnable(groups) {
			report.Hooks = append(report.Hooks, string(ev))
		}
	}

	for _, u := range cfg.Unsupported() {
		report.add("hook", string(u.Event), u.Reason)
	}

	out, err := cfg.Marshal()
	if err != nil {
		return fmt.Errorf("pluginstore: marshal hooks: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(dst, "hooks"), 0o755); err != nil {
		return fmt.Errorf("pluginstore: create hooks dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dst, "hooks", "hooks.json"), out, 0o644); err != nil {
		return fmt.Errorf("pluginstore: write converted hooks: %w", err)
	}
	return nil
}

// manifestComponents returns what the plugin's manifest declares, by
// key. None for a plugin without a manifest, or with one that does not
// parse: the installer reports that.
func manifestComponents(src string) (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(manifestFile(src, manifestName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pluginstore: read manifest: %w", err)
	}
	var declared map[string]json.RawMessage
	if json.Unmarshal(data, &declared) != nil {
		return nil, nil
	}
	// A null is a key left out.
	maps.DeleteFunc(declared, func(_ string, v json.RawMessage) bool { return string(v) == "null" })
	return declared, nil
}

// eventHasRunnable reports whether any group under an event has a runnable
// (command) hook.
func eventHasRunnable(groups []hookspec.Group) bool {
	for _, g := range groups {
		for _, h := range g.Hooks {
			if h.Runnable() {
				return true
			}
		}
	}
	return false
}

// --- helpers ---

// nameSanitizer collapses runs of characters outside nib's name alphabet
// (lowercase alnum, underscore, dash) into a single dash.
var nameSanitizer = regexp.MustCompile(`[^a-z0-9_-]+`)

// namespaceRefs maps a list of plugin-local skill references through
// [namespacedName] so they match the converter's emitted skill names.
// Empty results (a ref that sanitizes to nothing) are dropped.
func namespaceRefs(pluginName string, refs []string) []string {
	if len(refs) == 0 {
		return nil
	}
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		if n := namespacedName(pluginName, r); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// namespacedName builds a nib-valid, plugin-namespaced command/skill
// name: "<plugin>-<base>", lowercased and sanitized. Returns "" when
// nothing valid survives.
func namespacedName(pluginName, base string) string {
	return sanitizeName(pluginName + "-" + base)
}

// sanitizeName lowers raw and keeps what a command or skill name may
// hold; "" when nothing valid is left.
func sanitizeName(raw string) string {
	return strings.Trim(nameSanitizer.ReplaceAllString(strings.ToLower(raw), "-"), "-_")
}

// bareName is a command's own name, sanitized, as the one optional alias
// of its namespaced form; none when nothing valid is left of it.
func bareName(base, namespaced string) []string {
	bare := sanitizeName(base)
	if bare == "" || bare == namespaced {
		return nil
	}
	return []string{bare}
}

// parseGrants extracts the allowed-tools and disallowed-tools grants from
// a skill/command frontmatter map. A malformed grant is an error, not a
// silent drop: converting an artifact with a broad allow but a dropped
// (malformed) deny would weaken the imported policy. Callers skip and
// report the artifact on error.
func parseGrants(fm map[string]any) (allow, deny []toolperm.Rule, err error) {
	allow, aerr := toolperm.ParseField(fm["allowed-tools"])
	if aerr != nil {
		return nil, nil, fmt.Errorf("allowed-tools: %w", aerr)
	}
	deny, derr := toolperm.ParseField(fm["disallowed-tools"])
	if derr != nil {
		return nil, nil, fmt.Errorf("disallowed-tools: %w", derr)
	}
	return allow, deny, nil
}

// stringField reads a string frontmatter field, empty when absent.
func stringField(fm map[string]any, key string) string {
	if s, ok := fm[key].(string); ok {
		return s
	}
	return ""
}

// noteVars records unresolved runtime variables once each.
// expand fills the variables of s that are known now and notes the rest.
func (r *ConvertReport) expand(s string, vars Vars) string {
	out, unresolved := expandVars(s, vars)
	noteVars(r, unresolved)
	return out
}

func noteVars(report *ConvertReport, names []string) {
	for _, n := range names {
		already := slices.ContainsFunc(report.Unsupported, func(u Unsupported) bool {
			return u.Kind == "var" && u.Name == n
		})
		if !already {
			report.add("var", n, "runtime variable left unexpanded (supply at M5)")
		}
	}
}

// writeMarkdown writes a nib markdown artifact with YAML frontmatter and
// a body, creating parent directories.
func writeMarkdown(path string, meta any, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	y, err := yaml.Marshal(meta)
	if err != nil {
		return fmt.Errorf("pluginstore: marshal frontmatter: %w", err)
	}
	content := "---\n" + string(y) + "---\n\n" + strings.TrimLeft(body, "\n")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return fmt.Errorf("pluginstore: write %s: %w", path, err)
	}
	return nil
}
