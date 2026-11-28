package worktree

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/latebit-io/nib/kit/proc"
)

// repo makes a repository with one commit, with git's own and the
// person's settings kept out, and the cache directory in a temp dir.
func repo(t *testing.T) string {
	t.Helper()
	if res := proc.Exec(context.Background(), proc.Command{Name: "git", Args: []string{"--version"}}); res.StartErr != nil {
		t.Skip("git is not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "a.txt"},
		{"-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-q", "-m", "first"},
	} {
		if _, err := git(context.Background(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestTree: a worktree with no changes goes, branch and all; one with
// changes stays, and Finish says where.
func TestTree(t *testing.T) {
	ctx := context.Background()
	r := repo(t)
	clean, err := Add(ctx, r, "Code Reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(clean.Branch, "nib/code-reviewer-") {
		t.Errorf("branch = %q", clean.Branch)
	}
	if data, err := os.ReadFile(filepath.Join(clean.Dir, "a.txt")); err != nil || string(data) != "a\n" {
		t.Fatalf("the worktree lacks the project: %q, %v", data, err)
	}
	if note := clean.Finish(); note != "" {
		t.Errorf("an unchanged worktree: %q; want it removed silently", note)
	}
	if _, err := os.Stat(clean.Dir); !os.IsNotExist(err) {
		t.Errorf("the unchanged worktree is still there: %v", err)
	}
	if out, _ := git(ctx, r, "branch", "--list", clean.Branch); out != "" {
		t.Errorf("its branch is still there: %q", out)
	}

	changed, err := Add(ctx, r, "writer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := git(context.Background(), r, "worktree", "remove", "--force", changed.Dir); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile(filepath.Join(changed.Dir, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	note := changed.Finish()
	if !strings.Contains(note, changed.Dir) || !strings.Contains(note, changed.Branch) {
		t.Errorf("note = %q; want the directory and branch", note)
	}
	if _, err := os.Stat(filepath.Join(changed.Dir, "b.txt")); err != nil {
		t.Errorf("the changed worktree was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r, "b.txt")); !os.IsNotExist(err) {
		t.Errorf("the change reached the project: %v", err)
	}
}

// TestAdd_NotARepository: without a repository there is no worktree.
func TestAdd_NotARepository(t *testing.T) {
	if res := proc.Exec(context.Background(), proc.Command{Name: "git", Args: []string{"--version"}}); res.StartErr != nil {
		t.Skip("git is not installed")
	}
	if _, err := Add(context.Background(), t.TempDir(), "x"); err == nil {
		t.Error("want an error outside a repository")
	}
}
