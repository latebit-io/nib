// Package command registers and dispatches slash commands.
package command

import (
	"context"

	"github.com/latebit-io/nib/kit/toolperm"
)

// Definition describes a command for /help, registration and diagnostics.
type Definition struct {
	// Name is the canonical lowercase name, without the slash.
	Name string

	// Aliases are alternate names the registry resolves to Name.
	Aliases []string

	// OptionalAliases are names the command answers to while unclaimed.
	OptionalAliases []string

	// Description is the one-line text shown by /help.
	Description string

	// Source says where the command came from.
	Source Source

	// AllowedTools and DisallowedTools are the command's tool-permission grants.
	AllowedTools    []string
	DisallowedTools []string
}

// Permissions compiles the tool grants into a [toolperm.Matcher].
func (d Definition) Permissions() *toolperm.Matcher {
	allow, aerr := toolperm.ParseField(d.AllowedTools)
	deny, derr := toolperm.ParseField(d.DisallowedTools)
	if aerr != nil || derr != nil {
		return toolperm.DenyAll()
	}
	return toolperm.New(allow, deny)
}

// Source identifies where a command originated.
type Source struct {
	// Kind classifies the origin for shadowing precedence.
	Kind SourceKind

	// Path names the origin: a package, file or server.
	Path string
}

// SourceKind classifies a command's origin.
type SourceKind int

const (
	// SourceBuiltin is for commands compiled into a binary.
	SourceBuiltin SourceKind = iota

	// SourceMCP is for commands exposed by an MCP server.
	SourceMCP

	// SourceGlobal marks markdown commands from the user's config directory.
	SourceGlobal

	// SourceProject marks markdown commands from the project root.
	SourceProject

	// SourcePlugin marks commands imported from a managed plugin.
	SourcePlugin
)

// String returns the kind's short lowercase label.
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

// Command is the interface every registered command implements.
type Command interface {
	// Definition returns the command's name, aliases, description and source.
	Definition() Definition
}

// HandlerCommand is a command implemented in Go.
type HandlerCommand interface {
	Command

	// Handle runs the command with the raw argument string.
	Handle(ctx context.Context, sess Session, args string) error
}

// PromptCommand is a command rendered from a text template.
type PromptCommand interface {
	Command

	// Render expands the template with args into the prompt.
	Render(args string) (prompt string, err error)
}

// Poster is an optional [Session] that runs work later.
type Poster interface {
	Post(fn func())
}
