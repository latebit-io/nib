// Package todo is the agent's to-do list: the steps of a longer task,
// which the model keeps up to date and a front end shows as its plan.
package todo

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/llm"
)

// Name is the tool's name. Claude Code calls its own TodoWrite.
const Name = "todo_write"

// Status is where a step stands. The values are ACP's plan statuses.
type Status string

const (
	// Pending is a step not begun.
	Pending Status = "pending"
	// InProgress is the step being worked on.
	InProgress Status = "in_progress"
	// Completed is a step done.
	Completed Status = "completed"
)

// Item is one step of the list.
type Item struct {
	// Content is the step, in a few words.
	Content string `json:"content" desc:"The step, in a few words."`
	// Status is where the step stands.
	Status Status `json:"status" desc:"Where the step stands." enum:"pending,in_progress,completed"`
}

// args are the tool's arguments: the whole list, each time.
type args struct {
	Todos []Item `json:"todos" desc:"The whole list, in order. Send it complete each time."`
}

// maxItems and maxStep bound the list: a plan is a few short steps, and
// an editor is sent it whole, in one message.
const (
	maxItems = 50
	maxStep  = 500
)

// Tool returns the tool that sets the list. It keeps nothing: a front end
// reads the list from the call, and the model from its own history.
func Tool() agent.Tool {
	return agent.NewTool(Name, "Set the to-do list for the current task: send the whole list, "+
		"each step pending, in_progress or completed. Use it for work of three or more steps, "+
		"not for a simple question or a one-step change; keep one step in_progress and mark each "+
		"completed as soon as it is done.", run)
}

func run(_ context.Context, a args) (string, error) {
	if err := check(a.Todos); err != nil {
		return "", err
	}
	done := 0
	for _, item := range a.Todos {
		if item.Status == Completed {
			done++
		}
	}
	return fmt.Sprintf("The list is set: %d of %d steps done.", done, len(a.Todos)), nil
}

// check reports why a list cannot be set, or nil.
func check(items []Item) error {
	if len(items) > maxItems {
		return fmt.Errorf("%d steps; a list takes at most %d", len(items), maxItems)
	}
	for i, item := range items {
		switch {
		case strings.TrimSpace(item.Content) == "":
			return fmt.Errorf("step %d has no content", i+1)
		case len(item.Content) > maxStep:
			return fmt.Errorf("step %d is %d bytes; a step takes at most %d: say it in a few words", i+1, len(item.Content), maxStep)
		}
	}
	return nil
}

// schema is the tool's parameters, derived once for Parse.
var schema = sync.OnceValue(func() llm.FunctionParams { return Tool().Definition().Function.Parameters })

// Parse reads the list from a call's arguments, for a front end that
// shows it. A list the tool would refuse is an error.
func Parse(arguments string) ([]Item, error) {
	a, err := llm.DecodeArguments[args](schema(), arguments)
	if err != nil {
		return nil, err
	}
	return a.Todos, check(a.Todos)
}
