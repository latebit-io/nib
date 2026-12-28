// Package workspace is the shell and file tools extension.
package workspace

import (
	"context"
	"fmt"
	"strings"

	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/tools/bash"
	"github.com/latebit-io/nib/kit/tools/files"
	"github.com/latebit-io/nib/kit/tools/search"
)

// Name is what configuration and flags call the extension.
const Name = "workspace"

// prompt is the extension's system-prompt text; %s the root.
const prompt = `## Workspace

You work in the project at %s. The file tools (read_file, write_file, edit_file, glob, list_dir, search_project) cannot reach outside it. Find text with search_project and files with glob. Read a file before you edit it, and prefer edit_file over rewriting a whole file. Use bash to build, test and inspect.`

// Spec returns the extension, on by default.
func Spec() extension.Spec {
	return extension.Spec{
		Name:        Name,
		Description: "a shell, and file and search tools confined to the project",
		Default:     true,
		New:         build,
	}
}

func build(_ context.Context, env extension.Env) (extension.Extension, error) {
	ft, err := files.New(env.Root, env.Dir, files.Through(env.Editor))
	if err != nil {
		return extension.Extension{}, err
	}
	var shellOptions []bash.Option
	if gate := env.Permission; gate != nil {
		// An approval lifts the shell's refusal for one call.
		shellOptions = append(shellOptions, bash.ApprovedBy(gate.Approved))
		gate.Register(bash.Name, shellPolicy)
		gate.Register(files.WriteName, changePolicy(ft.PreviewWrite))
		gate.Register(files.EditName, changePolicy(ft.PreviewEdit))
		for _, reader := range []string{files.ReadName, files.GlobName, files.ListName, "search_project"} {
			gate.Register(reader, permission.Unasked)
		}
	}
	shell := bash.New(env.Dir, shellOptions...)
	tools := append([]kit.Tool{shell}, ft.Tools()...)
	// bash refuses grep and find and names this tool instead.
	tools = append(tools, search.New(env.Dir, ft.Search))
	return extension.Extension{
		Toolset: kit.Toolset{Tools: tools},
		Prompt:  fmt.Sprintf(prompt, env.Root),
		Close:   ft.Close,
	}, nil
}

// shellPolicy shows the command and the shell's refusal reason.
func shellPolicy(args string) permission.Check {
	command := bash.CommandOf(args)
	// Only what a shell skips is trimmed; last spaces stay.
	shown := strings.TrimRight(strings.TrimLeft(command, " \t\n"), "\n")
	if shown == "" {
		// Bad arguments skip the question; the shell reports them.
		return permission.Check{Skip: true}
	}
	class, _ := bash.Classify(command)
	if class == bash.GuardSearch {
		return permission.Check{Skip: true}
	}
	return permission.Check{Detail: shown, Reason: class.Reason(), Scope: command}
}

// changePolicy shows a file change's path and its preview.
func changePolicy(preview func(args string) string) permission.Policy {
	return func(args string) permission.Check {
		// Unparsable arguments are still asked about, without a path.
		return permission.Check{Detail: files.PathOf(args), Preview: func() string { return preview(args) }}
	}
}
