// Package todo is the extension that gives an agent a to-do list for a
// longer task, which an editor shows as the agent's plan.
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

// Spec returns the extension, on by default: an editor shows the list
// as the agent's plan.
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
		// No prompt text: the tool's description says when to use it.
		Toolset: kit.Toolset{Tools: []kit.Tool{todo.Tool()}},
	}, nil
}
