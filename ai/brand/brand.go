// Package brand holds the product's brand strings.
package brand

import (
	"fmt"
	"os"
	"path/filepath"
)

const (
	// Name is the product's name for people and programs.
	Name = "nib"

	// EnvPrefix is the prefix of the product's environment variables.
	EnvPrefix = "NIB_"

	// ConfigDirName names the product's directory in the cache directory.
	ConfigDirName = Name

	// EnvConfigDir names the variable that puts [ConfigDir] somewhere else.
	EnvConfigDir = EnvPrefix + "CONFIG_DIR"

	// OAuthOriginator is the originator app name sent to OpenAI.
	OAuthOriginator = Name
)

// ConfigDir returns the product's config, sign-in and plugin directory.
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
