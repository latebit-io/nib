package hookspec

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Event is a lifecycle point at which hooks fire.
type Event string

const (
	// PreToolUse fires before a tool call.
	PreToolUse Event = "PreToolUse"
	// PostToolUse fires after a tool call completes.
	PostToolUse Event = "PostToolUse"
	// UserPromptSubmit fires when the user submits a prompt.
	UserPromptSubmit Event = "UserPromptSubmit"
	// SessionStart fires once when a session begins.
	SessionStart Event = "SessionStart"
	// Stop fires when the agent finishes a run / yields.
	Stop Event = "Stop"
	// SubagentStop fires when a spawned subagent finishes.
	SubagentStop Event = "SubagentStop"
	// PreCompact fires before conversation history is compacted.
	PreCompact Event = "PreCompact"
	// SessionEnd fires once when a session ends.
	SessionEnd Event = "SessionEnd"
	// Notification fires when the agent waits on the person.
	Notification Event = "Notification"
)

// Notification types, by their Claude Code names.
const (
	// PermissionPrompt is a tool call waiting for the person's approval.
	PermissionPrompt = "permission_prompt"
	// ElicitationDialog is an MCP server's question waiting for an answer.
	ElicitationDialog = "elicitation_dialog"
)

// known holds the events the engine can emit.
var known = map[Event]bool{
	PreToolUse: true, PostToolUse: true, UserPromptSubmit: true,
	SessionStart: true, Stop: true, SubagentStop: true, PreCompact: true, SessionEnd: true,
	Notification: true,
}

// Known reports whether the engine can emit the event.
func (e Event) Known() bool { return known[e] }

// HookType is the kind of action a hook performs.
type HookType string

const (
	// Command runs a shell command: JSON stdin, decision stdout.
	Command HookType = "command"
	// HTTP posts the event to a URL.
	HTTP HookType = "http"
	// MCPTool calls a configured MCP tool. Parsed, not yet run.
	MCPTool HookType = "mcp_tool"
	// Prompt asks the LLM to evaluate. Parsed, not yet run.
	Prompt HookType = "prompt"
	// Agent runs an agentic verifier. Parsed, not yet run.
	Agent HookType = "agent"
)

// Hook is one action run when its group matches.
type Hook struct {
	// Type selects the action kind.
	Type HookType `json:"type"`
	// Command is the command of a [Command] hook.
	Command CommandSpec `json:"command"`
	// Args, when set, run Command directly with these arguments.
	Args []string `json:"args,omitempty"`
	// Env are extra environment variables for a command hook.
	Env map[string]string `json:"env,omitempty"`
	// Timeout bounds a command/http hook, in seconds.
	Timeout int `json:"timeout,omitempty"`
	// URL is the endpoint for [HTTP] hooks.
	URL string `json:"url,omitempty"`
	// Server / Tool name an [MCPTool] hook.
	Server string `json:"server,omitempty"`
	Tool   string `json:"tool,omitempty"`
	// Prompt is the instruction for [Prompt] hooks.
	Prompt string `json:"prompt,omitempty"`
	// AgentName is the verifier for [Agent] hooks.
	AgentName string `json:"agent,omitempty"`
}

// Runnable reports whether nib can execute this hook.
func (h Hook) Runnable() bool { return h.Type == Command && !h.Command.Blank() }

// CommandSpec is a hook command and its authored form.
type CommandSpec struct {
	// Parts holds the command: one shell string or argv.
	Parts []string
	// Shell reports whether Parts is a single shell string.
	Shell bool
}

// UnmarshalJSON accepts a string or a string array.
func (c *CommandSpec) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		c.Parts, c.Shell = []string{s}, true
		return nil
	}
	var a []string
	if err := json.Unmarshal(b, &a); err != nil {
		return fmt.Errorf("command must be a string or string array: %w", err)
	}
	c.Parts, c.Shell = a, false
	return nil
}

// Blank reports whether the command is effectively empty.
func (c CommandSpec) Blank() bool {
	return len(c.Parts) == 0 || strings.TrimSpace(c.Parts[0]) == ""
}

// MarshalJSON emits the authored form: string or array.
func (c CommandSpec) MarshalJSON() ([]byte, error) {
	if c.Shell && len(c.Parts) == 1 {
		return json.Marshal(c.Parts[0])
	}
	return json.Marshal(c.Parts)
}

// Group binds a tool-name matcher to its hooks.
type Group struct {
	// Matcher selects the tools the group applies to.
	Matcher string `json:"matcher"`
	// Hooks run when the event fires and Matcher matches.
	Hooks []Hook `json:"hooks"`

	re    *regexp.Regexp // compiled Matcher; nil ⇒ compile lazily
	names []string       // a matcher of names, split by compile
}

// matcherCache memoizes matchers compiled for Groups that bypassed [Parse].
var matcherCache sync.Map // pattern → *regexp.Regexp

// Matches reports whether the group applies to tool.
func (g Group) Matches(tool string) bool {
	if g.Matcher == "" || g.Matcher == "*" {
		return true
	}
	if g.names != nil {
		return slices.Contains(g.names, tool)
	}
	if names, ok := nameList(g.Matcher); ok {
		return slices.Contains(names, tool)
	}
	re := g.re
	if re == nil {
		if cached, ok := matcherCache.Load(g.Matcher); ok {
			re = cached.(*regexp.Regexp)
		} else {
			var err error
			if re, err = regexp.Compile(g.Matcher); err != nil {
				return false
			}
			matcherCache.Store(g.Matcher, re)
		}
	}
	return re.MatchString(tool)
}

// nameList splits a names-only matcher; ok false for regexes.
func nameList(matcher string) (names []string, ok bool) {
	for _, c := range matcher {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '_' || c == '-' || c == ' ' || c == ',' || c == '|':
		default:
			return nil, false
		}
	}
	for name := range strings.FieldsFuncSeq(matcher, func(c rune) bool { return c == '|' || c == ',' }) {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names, true
}

// compile builds the matcher regex or name list.
func (g *Group) compile() error {
	if g.Matcher == "" || g.Matcher == "*" {
		return nil
	}
	if names, ok := nameList(g.Matcher); ok {
		g.names = names
		return nil
	}
	re, err := regexp.Compile(g.Matcher)
	if err != nil {
		return fmt.Errorf("invalid matcher %q: %w", g.Matcher, err)
	}
	g.re = re
	return nil
}

// Config maps a hooks file's events to their groups.
type Config struct {
	// Hooks maps each configured event to its groups.
	Hooks map[Event][]Group
}

// Marshal renders the config in its on-disk JSON shape.
func (c Config) Marshal() ([]byte, error) {
	return json.MarshalIndent(hooksFile(c), "", "  ")
}

// Unsupported describes an element that parsed but cannot run.
type Unsupported struct {
	// Event is where the element appeared.
	Event Event
	// Reason explains why it cannot run yet.
	Reason string
}

// Unsupported returns the elements nib parsed but cannot honor.
func (c Config) Unsupported() []Unsupported {
	var out []Unsupported
	for ev, groups := range c.Hooks {
		if !ev.Known() {
			out = append(out, Unsupported{Event: ev, Reason: "unrecognized event"})
		}
		for _, g := range groups {
			for _, h := range g.Hooks {
				if h.Type != Command {
					out = append(out, Unsupported{Event: ev, Reason: fmt.Sprintf("%q hook type not yet runnable", h.Type)})
				}
			}
		}
	}
	return out
}

// hooksFile is the on-disk top-level shape: {"hooks": {<event>: [...]}}.
type hooksFile struct {
	Hooks map[Event][]Group `json:"hooks"`
}

// Parse decodes a hooks.json body and compiles its matchers.
func Parse(data []byte) (Config, error) {
	var f hooksFile
	if err := json.Unmarshal(data, &f); err != nil {
		return Config{}, fmt.Errorf("hookspec: parse hooks: %w", err)
	}
	for ev, groups := range f.Hooks {
		for i := range groups {
			if err := groups[i].compile(); err != nil {
				return Config{}, fmt.Errorf("hookspec: event %s: %w", ev, err)
			}
			for _, h := range groups[i].Hooks {
				// A command hook with a blank command is rejected.
				if h.Type == Command && h.Command.Blank() {
					return Config{}, fmt.Errorf("hookspec: event %s: command hook has an empty command", ev)
				}
			}
		}
		f.Hooks[ev] = groups
	}
	return Config(f), nil
}
