// Package command is the slash-command framework: a [HandlerCommand] is Go
// code with the [Session]; a [PromptCommand] is a text template and the only
// kind a markdown loader can build, so the trust boundary is the type.
package command

import (
	"context"

	"github.com/latebit-io/nib/kit/toolperm"
)

// Definition is the descriptive surface every command shares. It
// drives /help rendering, registration-time conflict resolution,
// and diagnostics.
type Definition struct {
	// Name is the canonical lowercase command name without the
	// leading slash. It must match [a-z0-9_-]+.
	Name string

	// Aliases are optional alternate names. Each must satisfy the
	// same character class as Name. The registry resolves aliases
	// to the canonical Name on lookup.
	Aliases []string

	// Description is the one-line text shown by /help.
	Description string

	// Source describes where this command came from — built-in,
	// project-local, user-global, or MCP-provided. Drives
	// shadowing precedence at registration time and is surfaced
	// in /help.
	Source Source

	// AllowedTools / DisallowedTools are the command's tool-permission
	// grants (the `allowed-tools` / `disallowed-tools` frontmatter).
	// Carried so an imported plugin command's grants survive; enforcement
	// of a per-command permission scope is a later milestone. Build a
	// matcher via [Definition.Permissions].
	AllowedTools    []string
	DisallowedTools []string
}

// Permissions compiles the command's allowed/disallowed tool grants into
// a [toolperm.Matcher]. It fails CLOSED: if either grant field is
// malformed the matcher permits nothing ([toolperm.DenyAll]), so a
// dropped disallowed-tools rule can never leave a broad allowed-tools
// rule active. A command with no allowed-tools yields a matcher that
// permits nothing.
func (d Definition) Permissions() *toolperm.Matcher {
	allow, aerr := toolperm.ParseField(d.AllowedTools)
	deny, derr := toolperm.ParseField(d.DisallowedTools)
	if aerr != nil || derr != nil {
		return toolperm.DenyAll()
	}
	return toolperm.New(allow, deny)
}

// Source identifies where a command originated. The kind drives
// shadowing precedence (builtin, then project > global > plugin > MCP);
// the path points at the origin for diagnostics.
type Source struct {
	// Kind classifies the origin for shadowing precedence.
	Kind SourceKind

	// Path is a human-readable pointer to the origin — package path
	// for builtins, file path for markdown, server name for MCP.
	// Free-form; intended for diagnostics, not for programmatic
	// dispatch.
	Path string
}

// SourceKind classifies a command's origin. Higher-precedence kinds
// shadow lower-precedence kinds at registration time without error;
// collisions within the same kind error.
type SourceKind int

const (
	// SourceBuiltin is for commands compiled into a binary. Nothing
	// shadows one: a file or server taking its name is [ErrReserved].
	SourceBuiltin SourceKind = iota

	// SourceMCP is for commands exposed by an MCP server. Lowest
	// precedence: the person authored the markdown kinds directly.
	SourceMCP

	// SourceGlobal is for commands authored as markdown under the
	// user's global config directory (e.g. ~/.config/nib/commands/).
	SourceGlobal

	// SourceProject is for commands authored as markdown under the
	// project root (.project/commands/). It shadows every kind but
	// builtin.
	SourceProject

	// SourcePlugin is for commands imported from a managed plugin's
	// converted tree: above MCP, below the person's own markdown. Its
	// rank is set in precedenceOrder, not by its iota position.
	SourcePlugin
)

// String returns the short lowercase label for the kind ("builtin",
// "mcp", "global", "project", "plugin"); unknown values render as
// "unknown". Shared by /help tags and plugin introspection.
func (k SourceKind) String() string {
	switch k {
	case SourceBuiltin:
		return "builtin"
	case SourceMCP:
		return "mcp"
	case SourceGlobal:
		return "global"
	case SourceProject:
		return "project"
	case SourcePlugin:
		return "plugin"
	default:
		return "unknown"
	}
}

// Command is the marker every registered command implements.
// Concrete commands implement [HandlerCommand] (Go code) or
// [PromptCommand] (text template). The dispatcher type-switches on
// the concrete type — there is no discriminator field on Definition.
type Command interface {
	// Definition returns the command's descriptive surface. It must
	// return a stable value across calls.
	Definition() Definition
}

// HandlerCommand is a command implemented in Go code. Its [Handle]
// method receives a [Session] for kit-level mutations (display
// inline, submit a synthesized prompt) and the user's raw argument
// string. Domain-specific mutations are NOT on Session — handlers
// that need them capture their domain dependency at construction
// (see coding/command/compact for the pattern).
type HandlerCommand interface {
	Command

	// Handle runs the command. Errors are wrapped in [CommandError]
	// by the dispatcher and surfaced to the frontend; the handler
	// itself need not wrap.
	Handle(ctx context.Context, sess Session, args string) error
}

// PromptCommand is a command whose body is a text template. The
// dispatcher calls [Render] with the user's argument string; the
// returned prompt is submitted to the agent through
// [Session.SubmitPrompt] as if the user had typed it. A
// PromptCommand has no access to Session — that is the
// architectural firewall that keeps markdown-loadable commands from
// silently inheriting session-mutation power.
type PromptCommand interface {
	Command

	// Render expands the template against args and returns the text
	// to submit. Template engines that fail (e.g. unbalanced
	// substitutions) return a non-nil error; the dispatcher wraps
	// it in [CommandError].
	Render(args string) (prompt string, err error)
}

// Poster is an optional [Session] that runs work later on its own loop.
// A command that waits on something outside hands the rest back this
// way, so the frontend stays free to ask the person meanwhile.
type Poster interface {
	Post(fn func())
}

// Completer is implemented by commands that offer argument
// autocomplete. Optional — frontends type-assert and skip if
// absent. Phase 1 ships zero implementations; the interface exists
// so frontends can build autocomplete without touching kit later.
type Completer interface {
	// Complete returns candidate completions for the given argument
	// prefix. Returning an empty slice means "no suggestions"; the
	// frontend renders that as silence.
	Complete(ctx context.Context, prefix string) []string
}
