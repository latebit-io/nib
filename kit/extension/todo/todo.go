// Package todo is the agent's to-do list extension.
package todo

import (
	"context"

	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/tools/todo"
)

// Name is what configuration and flags call the extension.
const Name = "todo"

// Spec returns the extension, on by default.
func Spec() extension.Spec {
	return extension.Spec{
		Name:        Name,
		Description: "a to-do list the model keeps for a longer task, shown as its plan",
		Default:     true,
		New:         build,
	}
}

func build(_ context.Context, env extension.Env) (extension.Extension, error) {
	// Setting the list changes nothing outside the conversation.
	if gate := env.Permission; gate != nil {
		gate.Register(todo.Name, permission.Unasked)
	}
	return extension.Extension{
		// The extension brings no prompt text.
		Toolset: kit.Toolset{Tools: []kit.Tool{todo.Tool()}},
	}, nil
}
