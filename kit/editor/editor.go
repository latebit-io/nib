// Package editor is the port to an editor that has the project's files
// open: text is read as the editor has it, unsaved changes included,
// and written through it. A frontend implements it; tools import this.
package editor

import "context"

// Files reads and writes text by absolute path.
type Files interface {
	// ReadText returns the text of a file on the disk, as the editor
	// has it now.
	ReadText(ctx context.Context, path string) (string, error)
	// WriteText replaces a file's text, creating the file when it does
	// not exist.
	WriteText(ctx context.Context, path, text string) error
}
