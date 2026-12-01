// Package brand holds the product's brand strings, so a rebrand edits
// one file. No other package may hardcode "nib" in their place. A knob
// only one package reads is declared there, built on [EnvPrefix].
package brand

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	// Name is the product's user-facing name, and what it calls itself
	// to other programs. To rebrand, change this and EnvPrefix.
	Name = "nib"

	// EnvPrefix is the namespace prefix for the product's environment
	// variables. Must equal strings.ToUpper(Name) + "_".
	EnvPrefix = "NIB_"

	// ConfigDirName names the product's directory in the cache directory,
	// and in the user config directory, where earlier releases kept what
	// [ConfigDir] now holds.
	ConfigDirName = Name

	// OAuthOriginator is the originator app name sent to OpenAI during
	// the browser auth flow.
	OAuthOriginator = Name
)

// EnvConfigDir names the variable that puts [ConfigDir] somewhere else.
const EnvConfigDir = EnvPrefix + "CONFIG_DIR"

// ConfigDir returns the product's own directory: ".nib" in the person's
// home, or where [EnvConfigDir] says. While ~/.nib is not there and the
// one earlier releases used is, that one is returned ([AdoptConfigDir]).
func ConfigDir() (string, error) {
	dir, legacy, err := configDirs()
	if err != nil {
		return "", err
	}
	if !exists(dir) && exists(legacy) {
		return legacy, nil
	}
	return dir, nil
}

// AdoptConfigDir moves the directory earlier releases used to ~/.nib,
// once, leaving a link for builds that still look there: from is the old
// place when it moved. Nothing is done with both there, or neither.
func AdoptConfigDir() (from string, err error) {
	dir, legacy, err := configDirs()
	if err != nil {
		return "", err
	}
	if exists(dir) || !exists(legacy) {
		return "", nil
	}
	if err := os.Rename(legacy, dir); err != nil {
		return "", fmt.Errorf("brand: move %s to %s: %w", legacy, dir, err)
	}
	if err := os.Symlink(dir, legacy); err != nil {
		return legacy, fmt.Errorf("brand: earlier builds will not find %s: %w", dir, err)
	}
	return legacy, nil
}

// configDirs returns the directory in the home and the earlier one in
// the user config directory ("" when that cannot be resolved). A
// directory [EnvConfigDir] names stands alone: it has no earlier one.
func configDirs() (dir, legacy string, err error) {
	if dir := os.Getenv(EnvConfigDir); dir != "" {
		return dir, "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("brand: resolve home dir: %w", err)
	}
	if config, err := os.UserConfigDir(); err == nil {
		legacy = filepath.Join(config, ConfigDirName)
	}
	return filepath.Join(home, "."+Name), legacy, nil
}

// exists reports whether path is there; "" is not.
func exists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return !errors.Is(err, fs.ErrNotExist)
}
