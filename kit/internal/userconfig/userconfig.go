// Package userconfig names nib's files in its directory in the user's
// home, which a repository cannot write to.
package userconfig

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/latebit-io/nib/ai/brand"
)

// Path is name in nib's own directory in the user's home, ~/.nib.
func Path(name string) (string, error) {
	dir, err := brand.ConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve the config dir: %w", err)
	}
	return filepath.Join(dir, name), nil
}

// PathOr is the value of the environment variable env when it is set,
// else [Path] of name: how a person moves one of nib's directories.
func PathOr(env, name string) (string, error) {
	if override := os.Getenv(env); override != "" {
		return override, nil
	}
	return Path(name)
}

// CachePath is name in nib's directory under the user's cache directory:
// what nib can make again, or keeps only while a session runs.
func CachePath(name string) (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("resolve user cache dir: %w", err)
	}
	return filepath.Join(dir, brand.ConfigDirName, name), nil
}
