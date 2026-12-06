// Package editor reads and writes text through an editor.
package editor

import "context"

// Files reads and writes text by absolute path.
type Files interface {
	// ReadText returns path's text as the editor has it.
	ReadText(ctx context.Context, path string) (string, error)
	// WriteText replaces a file's text, creating it when missing.
	WriteText(ctx context.Context, path, text string) error
}
