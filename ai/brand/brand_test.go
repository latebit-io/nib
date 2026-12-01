package brand

import (
	"path/filepath"
	"testing"
)

// TestConfigDir: the directory is .nib in the home, unless the variable
// names another.
func TestConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(EnvConfigDir, "")
	if got, err := ConfigDir(); err != nil || got != filepath.Join(home, ".nib") {
		t.Errorf("ConfigDir = %q, %v; want .nib in %s", got, err, home)
	}
	elsewhere := filepath.Join(home, "elsewhere")
	t.Setenv(EnvConfigDir, elsewhere)
	if got, err := ConfigDir(); err != nil || got != elsewhere {
		t.Errorf("with %s set: ConfigDir = %q, %v; want %s", EnvConfigDir, got, err, elsewhere)
	}
}
