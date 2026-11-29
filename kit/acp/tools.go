package acp

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/latebit-io/nib/kit/internal/termsafe"
	"github.com/latebit-io/nib/kit/tools/bash"
	"github.com/latebit-io/nib/kit/tools/files"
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
// a session working in dir. Any other call is shown by its tool's name.
// A whole-file write has no diff: its arguments do not say what it replaces.
func Tools(dir string) Describer {
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(dir, p)
	}
	return func(name, args string) View {
		var a struct {
			Path      string `json:"path"`
			Offset    int    `json:"offset"`
			OldString string `json:"old_string"`
			NewString string `json:"new_string"`
			Pattern   string `json:"pattern"`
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
			return View{Title: "Edit " + a.Path, Kind: KindEdit, Locations: at,
				Diffs: []Diff{{Path: abs(a.Path), Old: &a.OldString, New: a.NewString}}}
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

// call is the tool call an editor is told of when it starts.
func (d Describer) call(id, name, args string) toolCall {
	v := View{Title: name}
	if d != nil {
		v = d(name, args)
	}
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
