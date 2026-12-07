//go:build unix

package llmconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSaveSelection_Concurrent checks saves at once all land.
func TestSaveSelection_Concurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llm.json")
	if err := os.WriteFile(path, []byte(`{"note":"kept"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	const n = 32
	errs := make(chan error, n)
	for i := range n {
		go func() { errs <- saveSelectionToPath(path, fmt.Sprintf("p%d", i), fmt.Sprintf("m%d", i)) }()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	cfg := loadFile(path)
	if cfg == nil {
		t.Fatal("the file no longer loads")
	}
	for i := range n {
		if got := cfg.Profiles[fmt.Sprintf("p%d", i)].Model; got != fmt.Sprintf("m%d", i) {
			t.Errorf("profile p%d has model %q; want m%d", i, got, i)
		}
	}
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), `"note": "kept"`) {
		t.Errorf("the unknown field is gone: %s, %v", data, err)
	}
}

// TestSaveSelection_LockOnTheFile checks saves through a link take turns.
func TestSaveSelection_LockOnTheFile(t *testing.T) {
	home, dotfiles := t.TempDir(), t.TempDir()
	target, link := filepath.Join(dotfiles, "nib-llm.json"), filepath.Join(home, "llm.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	const n = 32
	errs := make(chan error, n)
	for i := range n {
		path := target
		if i%2 == 0 {
			path = link
		}
		go func() { errs <- saveSelectionToPath(path, fmt.Sprintf("p%d", i), fmt.Sprintf("m%d", i)) }()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	cfg := loadFile(target)
	for i := range n {
		if cfg == nil || cfg.Profiles[fmt.Sprintf("p%d", i)].Model != fmt.Sprintf("m%d", i) {
			t.Fatalf("after saves through both paths, p%d is missing from %+v", i, cfg)
		}
	}
	if _, err := os.Stat(target + ".lock"); err != nil {
		t.Errorf("no lock beside the file: %v", err)
	}
	if _, err := os.Lstat(link + ".lock"); err == nil {
		t.Error("a second lock sits beside the link")
	}

	// A read-only file in a read-only folder is named so.
	if os.Geteuid() == 0 {
		return
	}
	locked := t.TempDir()
	path := filepath.Join(locked, "llm.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(locked, 0o755); err != nil {
			t.Error(err)
		}
	})
	if err := saveSelectionToPath(path, "work", ""); err == nil || !strings.Contains(err.Error(), "is read-only and was left as it is") {
		t.Errorf("saving into a read-only folder: %v; want the read-only refusal", err)
	}
}
