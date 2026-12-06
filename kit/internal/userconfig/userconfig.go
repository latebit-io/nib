// Package userconfig names nib's files in the user's home.
package userconfig

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/latebit-io/nib/ai/brand"
)

// Path is name inside ~/.nib in the user's home.
func Path(name string) (string, error) {
	dir, err := brand.ConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve the config dir: %w", err)
	}
	return filepath.Join(dir, name), nil
}

// PathOr is env's value if set, else name's [Path].
func PathOr(env, name string) (string, error) {
	if override := os.Getenv(env); override != "" {
		return override, nil
	}
	return Path(name)
}

// CachePath is name in nib's user cache directory.
func CachePath(name string) (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("resolve user cache dir: %w", err)
	}
	return filepath.Join(dir, brand.ConfigDirName, name), nil
}
