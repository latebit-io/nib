package pluginstore

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// swapDir replaces final with staged, restoring final on failure.
func swapDir(staged, final string) error {
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return fmt.Errorf("pluginstore: create parent of %s: %w", final, err)
	}
	backup := final + ".old"
	if err := os.RemoveAll(backup); err != nil {
		return fmt.Errorf("pluginstore: clear stale backup %s: %w", backup, err)
	}
	hadExisting := false
	if _, err := os.Stat(final); err == nil {
		if err := os.Rename(final, backup); err != nil {
			return fmt.Errorf("pluginstore: back up %s: %w", final, err)
		}
		hadExisting = true
	}
	if err := os.Rename(staged, final); err != nil {
		if hadExisting {
			_ = os.Rename(backup, final) // restores the prior tree; error dropped
		}
		return fmt.Errorf("pluginstore: promote %s → %s: %w", staged, final, err)
	}
	if hadExisting {
		_ = os.RemoveAll(backup) // removes the superseded tree; error dropped
	}
	return nil
}

// withinDir reports whether target resolves inside base, symlinks followed.
func withinDir(base, target string) bool {
	rb, err := filepath.EvalSymlinks(base)
	if err != nil {
		return false
	}
	rt, err := resolveExisting(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(rb, rt)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

// resolveExisting resolves path's symlinks; a missing tail is re-appended.
func resolveExisting(path string) (string, error) {
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, nil
	}
	if _, lerr := os.Lstat(path); lerr == nil {
		// An existing path EvalSymlinks cannot resolve is an error.
		return "", fmt.Errorf("pluginstore: cannot resolve existing path %s", path)
	} else if !os.IsNotExist(lerr) {
		return "", lerr
	}
	parent, leaf := filepath.Split(path)
	parent = filepath.Clean(parent)
	if parent == path { // reached the root without an existing ancestor
		return "", os.ErrNotExist
	}
	rp, err := resolveExisting(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(rp, leaf), nil
}
