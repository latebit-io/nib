package brand

import (
	"os"
	"path/filepath"
	"testing"
)

// home points the home and the user config directory at a temp dir.
func home(t *testing.T) (dir, legacy string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, ".config"))
	t.Setenv("APPDATA", filepath.Join(root, "AppData", "Roaming"))
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, ".nib"), filepath.Join(config, ConfigDirName)
}

// TestConfigDir: the directory is ~/.nib; the earlier one is used while
// it alone is there, and moved once by AdoptConfigDir.
func TestConfigDir(t *testing.T) {
	dir, legacy := home(t)
	if got, err := ConfigDir(); err != nil || got != dir {
		t.Fatalf("a fresh home: ConfigDir = %q, %v; want %q", got, err, dir)
	}
	if from, err := AdoptConfigDir(); err != nil || from != "" {
		t.Errorf("nothing to move: AdoptConfigDir = %q, %v", from, err)
	}

	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "llm.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ConfigDir(); err != nil || got != legacy {
		t.Errorf("before the move: ConfigDir = %q, %v; want the earlier directory %q", got, err, legacy)
	}
	if from, err := AdoptConfigDir(); err != nil || from != legacy {
		t.Fatalf("AdoptConfigDir = %q, %v; want it moved from %q", from, err, legacy)
	}
	if got, err := ConfigDir(); err != nil || got != dir {
		t.Errorf("after the move: ConfigDir = %q, %v; want %q", got, err, dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "llm.json")); err != nil {
		t.Errorf("the moved file: %v", err)
	}
	// Builds that look in the earlier place still find the file.
	if _, err := os.Stat(filepath.Join(legacy, "llm.json")); err != nil {
		t.Errorf("through the link left behind: %v", err)
	}
	t.Setenv(EnvConfigDir, filepath.Join(dir, "elsewhere"))
	if got, err := ConfigDir(); err != nil || got != filepath.Join(dir, "elsewhere") {
		t.Errorf("with %s set: ConfigDir = %q, %v", EnvConfigDir, got, err)
	}
	t.Setenv(EnvConfigDir, "")
	// Both there: the new one is used and nothing is moved over it.
	if from, err := AdoptConfigDir(); err != nil || from != "" {
		t.Errorf("both there: AdoptConfigDir = %q, %v; want nothing done", from, err)
	}
}
