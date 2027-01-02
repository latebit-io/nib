package command

import (
	"context"
	"fmt"
	"strings"
)

// helpCommand lists its registry's commands by name, with sources.
type helpCommand struct {
	reg *Registry
	def Definition
}

// NewHelp returns the /help built-in bound to reg.
func NewHelp(reg *Registry) HandlerCommand {
	return &helpCommand{
		reg: reg,
		def: Definition{
			Name:        "help",
			Description: "List available commands.",
			Source: Source{
				Kind: SourceBuiltin,
				Path: "kit/command",
			},
		},
	}
}

// Definition implements [Command].
func (h *helpCommand) Definition() Definition { return h.def }

// Handle displays one line per registered command via [Session.Display].
func (h *helpCommand) Handle(_ context.Context, sess Session, _ string) error {
	cmds := h.reg.List()
	var b strings.Builder
	b.WriteString("Available commands:\n")
	if len(cmds) == 0 {
		b.WriteString("  (none registered)\n")
		sess.Display(b.String())
		return nil
	}

	const namePadWidth = 12
	for _, c := range cmds {
		d := c.Definition()
		nameField := "/" + d.Name
		pad := ""
		if l := len(nameField); l < namePadWidth {
			pad = strings.Repeat(" ", namePadWidth-l)
		}
		fmt.Fprintf(&b, "  %s%s  %s", nameField, pad, strings.Join(strings.Fields(d.Description), " "))
		if label := sourceLabel(d.Source.Kind); label != "" {
			fmt.Fprintf(&b, "  [%s]", label)
		}
		b.WriteByte('\n')
	}
	sess.Display(b.String())
	return nil
}

// sourceLabel returns k's /help tag, "" for a builtin.
func sourceLabel(k SourceKind) string {
	if k == SourceBuiltin {
		return ""
	}
	return k.String()
}
