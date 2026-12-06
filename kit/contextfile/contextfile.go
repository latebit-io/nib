// Package contextfile loads a repository's AGENTS.md or CLAUDE.md files.
package contextfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/latebit-io/nib/kit/internal/filecap"
)

// MaxBytes is the size cap for a context file.
const MaxBytes = 64 << 10 // 64 KiB

// candidates are the accepted file names, in preference order.
var candidates = []string{"AGENTS.md", "AGENTS.MD", "CLAUDE.md", "CLAUDE.MD"}

// File is one loaded context file.
type File struct {
	// Path is the file's absolute path, the section's label.
	Path string
	// Content is the file body, verbatim.
	Content string
}

// MaxTotalBytes caps a chain's combined size.
const MaxTotalBytes = 2 * MaxBytes

// Load returns root's context file, if one exists.
func Load(root string) ([]File, error) {
	return LoadChain(root, root)
}

// LoadChain returns context files from root down to dir.
func LoadChain(root, dir string) ([]File, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("contextfile: %w", err)
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("contextfile: %w", err)
	}
	// A dir outside root contributes nothing: only root's file loads.
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		rel = "."
	}
	// Reads are confined to root, symlinks included.
	confined, err := os.OpenRoot(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("contextfile: %w", err)
	}
	defer func() { _ = confined.Close() }() // close error dropped

	var files []File
	var errs []error
	total := 0
	// Nearest directory first; the total cap drops the farthest.
	for cur := rel; ; cur = filepath.Dir(cur) {
		f, ok, err := loadDir(confined, root, cur)
		switch {
		case err != nil:
			errs = append(errs, err)
		case ok && total+len(f.Content) > MaxTotalBytes:
			errs = append(errs, fmt.Errorf("contextfile: %s skipped: the chain exceeds the %d-byte total cap", f.Path, MaxTotalBytes))
		case ok:
			total += len(f.Content)
			files = append(files, f)
		}
		if cur == "." {
			break
		}
	}
	slices.Reverse(files)
	return files, errors.Join(errs...)
}

// loadDir reads dir's first existing candidate, if any.
func loadDir(confined *os.Root, root, dir string) (f File, ok bool, err error) {
	for _, name := range candidates {
		rel := filepath.Join(dir, name)
		body, err := filecap.ReadRoot(confined, rel, MaxBytes)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return File{}, false, fmt.Errorf("contextfile: %w", err)
		}
		return File{Path: filepath.Join(root, rel), Content: string(body)}, true, nil
	}
	return File{}, false, nil
}
