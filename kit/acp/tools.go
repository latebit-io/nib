package acp

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/latebit-io/nib/kit/internal/termsafe"
	"github.com/latebit-io/nib/kit/tools/bash"
	"github.com/latebit-io/nib/kit/tools/files"
	"github.com/latebit-io/nib/kit/tools/todo"
)

// maxTitle bounds the line a tool call is listed under.
const maxTitle = 120

// View is how one tool call is shown in the editor.
type View struct {
	// Title is the one line the call is listed under.
	Title string
	// Kind sorts it; empty means [KindOther].
	Kind Kind
	// Locations are the files it touches, for the editor to follow.
	Locations []Location
	// Diffs are the changes it makes, when its arguments say them.
	Diffs []Diff
	// Plan, when not nil, makes the call the agent's plan: the editor is
	// sent these steps once the call succeeds, and no tool call.
	Plan []PlanEntry
}

// PlanEntry is one step of the agent's plan, as ACP sends it.
type PlanEntry struct {
	// Content is the step.
	Content string `json:"content"`
	// Priority is high, medium or low.
	Priority string `json:"priority"`
	// Status is pending, in_progress or completed.
	Status string `json:"status"`
}

// Diff is one file's change. Old is nil for a file that is new.
type Diff struct {
	Path string
	Old  *string
	New  string
}

// Describer says how to show a call, from its tool's name and its raw
// JSON arguments.
type Describer func(name, args string) View

// Tools describes calls of kit's own tools (files, shell, search) for
// a session working in dir, and makes a to-do call the agent's plan. Any
// other call is shown by its tool's name. A write or an edit has no diff.
func Tools(dir string) Describer {
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(dir, p)
	}
	return func(name, args string) View {
		if name == todo.Name {
			return View{Title: name, Plan: planOf(args)}
		}
		var a struct {
			Path    string `json:"path"`
			Offset  int    `json:"offset"`
			Pattern string `json:"pattern"`
		}
		// Arguments that do not parse leave the call shown by name.
		if json.Unmarshal([]byte(args), &a) != nil {
			return View{Title: name}
		}
		var at []Location
		if a.Path != "" {
			at = []Location{{Path: abs(a.Path), Line: a.Offset}}
		}
		switch name {
		case files.ReadName:
			return View{Title: "Read " + a.Path, Kind: KindRead, Locations: at}
		case files.ListName:
			return View{Title: "List " + cmp.Or(a.Path, "."), Kind: KindRead}
		case files.WriteName:
			return View{Title: "Write " + a.Path, Kind: KindEdit, Locations: at}
		case files.EditName:
			return View{Title: "Edit " + a.Path, Kind: KindEdit, Locations: at}
		case files.PatchName:
			touched := files.PatchFiles(args)
			v := View{Title: "Patch " + strings.Join(touched, ", "), Kind: KindEdit}
			for _, p := range touched {
				v.Locations = append(v.Locations, Location{Path: abs(p)})
			}
			return v
		case files.GlobName:
			return View{Title: "Find " + a.Pattern, Kind: KindSearch}
		case "search_project":
			return View{Title: "Search " + a.Pattern, Kind: KindSearch}
		case bash.Name:
			return View{Title: bash.CommandOf(args), Kind: KindExecute}
		}
		return View{Title: name}
	}
}

// planOf is the plan a to-do call sets, or nil when its list will not be set.
func planOf(args string) []PlanEntry {
	items, err := todo.Parse(args)
	if err != nil {
		return nil // shown as the call; the tool tells the model what is wrong
	}
	plan := make([]PlanEntry, len(items))
	for i, item := range items {
		plan[i] = PlanEntry{Content: item.Content, Priority: "medium", Status: string(item.Status)}
	}
	return plan
}

// view is how a call is shown; without a describer, by its tool's name.
func (d Describer) view(name, args string) View {
	if d == nil {
		return View{Title: name}
	}
	return d(name, args)
}

// call is the tool call an editor is told of when it starts.
func (d Describer) call(id, name, args string) toolCall {
	v := d.view(name, args)
	tc := toolCall{
		ToolCallID: id, Name: name, Status: statusPending, Locations: v.Locations,
		Title: termsafe.Line(cmp.Or(v.Title, name), maxTitle),
		Kind:  cmp.Or(v.Kind, KindOther),
	}
	// Arguments the model wrote as something other than JSON are left out.
	if json.Valid([]byte(args)) {
		tc.RawInput = json.RawMessage(args)
	}
	for _, diff := range v.Diffs {
		tc.Content = append(tc.Content, toolContent{Type: "diff", Path: diff.Path, OldText: diff.Old, NewText: &diff.New})
	}
	return tc
}
