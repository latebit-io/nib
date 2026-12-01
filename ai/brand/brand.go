// Package brand holds the product's brand strings, so a rebrand edits
// one file. No other package may hardcode "nib" in their place. A knob
// only one package reads is declared there, built on [EnvPrefix].
package brand

import (
	"fmt"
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

	// ConfigDirName names the product's directory in the cache directory.
	ConfigDirName = Name

	// EnvConfigDir names the variable that puts [ConfigDir] somewhere else.
	EnvConfigDir = EnvPrefix + "CONFIG_DIR"

	// OAuthOriginator is the originator app name sent to OpenAI during
	// the browser auth flow.
	OAuthOriginator = Name
)

// ConfigDir returns the product's own directory, for config, sign-ins
// and plugins: ".nib" in the person's home, or where [EnvConfigDir] says.
func ConfigDir() (string, error) {
	if dir := os.Getenv(EnvConfigDir); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("brand: resolve home dir: %w", err)
	}
	return filepath.Join(home, "."+Name), nil
}
