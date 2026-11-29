// Package patch is the extension that gives an agent apply_patch, in
// the patch format OpenAI's models are trained on.
package patch

import (
	"context"
	"strings"

	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/tools/files"
)

// Name is what configuration and flags call the extension.
const Name = "patch"

// prompt is the extension's part of the system prompt.
const prompt = `## Patches

apply_patch changes several files, or several places in one file, in one call. Give enough context lines for each chunk to be found, and an @@ line naming the function or block when the same lines occur more than once.`

// Spec returns the extension, off by default: models trained on
// another edit format do better with edit_file.
func Spec() extension.Spec {
	return extension.Spec{
		Name:        Name,
		Description: "apply_patch, the patch format OpenAI's models are trained on",
		New:         build,
	}
}

func build(_ context.Context, env extension.Env) (extension.Extension, error) {
	ft, err := files.New(env.Root, env.Dir, files.Through(env.Editor))
	if err != nil {
		return extension.Extension{}, err
	}
	if gate := env.Permission; gate != nil {
		// Allowing it always covers the tool, as for the other file changes.
		gate.Register(files.PatchName, func(args string) permission.Check {
			return permission.Check{
				Detail:  strings.Join(files.PatchFiles(args), ", "),
				Preview: func() string { return ft.PreviewPatch(args) },
			}
		})
	}
	return extension.Extension{
		Toolset: kit.Toolset{Tools: []kit.Tool{ft.PatchTool()}},
		Prompt:  prompt,
		Close:   ft.Close,
	}, nil
}
