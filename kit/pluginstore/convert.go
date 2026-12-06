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

// ConvertReport summarizes a CC→nib conversion's output and unsupported components.
type ConvertReport struct {
	// Commands are the converted command names (namespaced).
	Commands []string
	// Skills are the converted skill names (namespaced).
	Skills []string
	// Agents are the converted subagent definition names (namespaced).
	Agents []string
	// Hooks lists lifecycle events having a runnable (command) hook.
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

// Unsupported is one recognized component or feature left untranslated.
type Unsupported struct {
	// Kind classifies the gap (e.g. "agent", "hooks", "skill-shell",
	// "mcp-transport", "var").
	Kind string
	// Name identifies the specific item (component name, var, …).
	Name string
	// Reason is a short human explanation.
	Reason string
}

// add appends an unsupported entry.
func (r *ConvertReport) add(kind, name, reason string) {
	r.Unsupported = append(r.Unsupported, Unsupported{Kind: kind, Name: name, Reason: reason})
}

// Convert turns src's CC plugin into nib artifacts in dst.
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

// mcpServer is one server definition, as plugins write it.
type mcpServer struct {
	Type    string            `json:"type,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	OAuth   json.RawMessage   `json:"oauth,omitempty"`
	// Cwd is read only to be reported.
	Cwd string `json:"cwd,omitempty"`
}

type mcpFileOut struct {
	Servers map[string]mcpServer `json:"mcpServers"`
}

// convertMCP merges the plugin's server definitions and writes <dst>/.mcp.json.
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
		// A file may wrap the servers in "mcpServers".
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
	// Forced requests the style whenever its plugin is on.
	Forced bool `yaml:"forced,omitempty"`
}

// convertStyles copies the plugin's output styles to <dst>/output-styles.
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

// convertLSP merges the plugin's language servers into <dst>/.lsp.json.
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
			// The first server by name keeps a contested language.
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
	// OptionalAliases holds the name the plugin gave the command.
	OptionalAliases []string `yaml:"optional-aliases,omitempty"`
	Description     string   `yaml:"description,omitempty"`
	AllowedTools    []string `yaml:"allowed-tools,omitempty"`
	DisallowedTools []string `yaml:"disallowed-tools,omitempty"`
}

// convertCommands translates <src>/commands/*.md into namespaced nib commands under <dst>/commands/.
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

// commandInput is one command before conversion.
type commandInput struct {
	label  string // what the report calls it
	base   string
	within string // base's directory part, kept when the file names itself
	named  bool   // the manifest named it
	data   []byte

	description string
	allowed     []any // nil when the entry sets none
}

// commandInputs returns a plugin's commands from files or manifest.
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

// convertSkills translates <src>/skills/<n>/SKILL.md into nib skills under <dst>/skills/<ns>/.
func convertSkills(src, dst, pluginName string, declared json.RawMessage, vars Vars, report *ConvertReport) error {
	dirs, err := skillDirs(componentPaths(src, "skills", declared, true, report))
	if err != nil {
		return err
	}
	seen := map[string]string{} // namespaced name → source skill dir
	for _, skillSrc := range dirs {
		// A root-level skill takes the plugin's name.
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
		// Normalizes `context`; an invalid value skips the skill.
		ctxMode := strings.ToLower(strings.TrimSpace(stringField(fm, "context")))
		if ctxMode != "" && ctxMode != "fork" {
			report.add("skill", file, fmt.Sprintf("invalid context %q; skipped", ctxMode))
			continue
		}
		// `agent:` references are dropped and reported.
		if strings.TrimSpace(stringField(fm, "agent")) != "" {
			report.add("skill", name, "agent: reference dropped (not yet supported)")
		}
		// Shell-bearing skills keep their grants and are reported.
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

// nibAgentMeta is the frontmatter of a converted subagent definition.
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

// convertAgents translates <src>/agents/*.md into nib subagent definitions under <dst>/agents/.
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
			// Skill references are rewritten to their namespaced names.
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

// convertHooks merges the plugin's hook configs ([configSources]) into <dst>/hooks/hooks.json.
func convertHooks(src, dst string, declared json.RawMessage, vars Vars, report *ConvertReport) error {
	sources, err := configSources(src, "hooks", "hooks/hooks.json", declared, report)
	if err != nil {
		return err
	}
	cfg := hookspec.Config{Hooks: map[hookspec.Event][]hookspec.Group{}}
	for _, s := range sources {
		data := s.data
		// Manifest events stand alone; a file wraps them.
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

// manifestComponents returns what the plugin's manifest declares, by key.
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

// eventHasRunnable reports whether groups hold a runnable (command) hook.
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

// nameSanitizer matches runs of characters outside nib's name alphabet.
var nameSanitizer = regexp.MustCompile(`[^a-z0-9_-]+`)

// namespaceRefs maps skill references through [namespacedName], dropping empty results.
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

// namespacedName builds "<plugin>-<base>", lowercased and sanitized, or "".
func namespacedName(pluginName, base string) string {
	return sanitizeName(pluginName + "-" + base)
}

// sanitizeName lowercases raw, replacing invalid runs with a dash.
func sanitizeName(raw string) string {
	return strings.Trim(nameSanitizer.ReplaceAllString(strings.ToLower(raw), "-"), "-_")
}

// bareName returns base, sanitized, as the one optional alias.
func bareName(base, namespaced string) []string {
	bare := sanitizeName(base)
	if bare == "" || bare == namespaced {
		return nil
	}
	return []string{bare}
}

// parseGrants extracts the allowed-tools and disallowed-tools grants from frontmatter.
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

// expand fills s's known variables and notes the rest.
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

// writeMarkdown writes YAML frontmatter and body, creating parent directories.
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
