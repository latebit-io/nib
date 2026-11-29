package acp

import (
	"context"

	"github.com/latebit-io/nib/kit/command"
)

// clear is /clear: it forgets the conversation.
type clear struct{ s *Session }

// Definition implements [command.Command].
func (clear) Definition() command.Definition {
	return command.Definition{
		Name: "clear", Description: "Forget the conversation and start over.",
		Source: command.Source{Kind: command.SourceBuiltin, Path: "kit/acp"},
	}
}

// Handle implements [command.HandlerCommand].
func (c clear) Handle(_ context.Context, sess command.Session, _ string) error {
	c.s.Clear()
	sess.Display("The conversation starts over.")
	return nil
}

// Commands returns the session's own command, /clear, for the host to
// register beside [command.NewHelp] and its own. Ending a session is
// the editor's to do.
func Commands(s *Session) []command.Command {
	return []command.Command{clear{s}}
}
