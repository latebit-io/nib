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

// TestTree_KeepsWhatCouldBeLost: an untracked file hidden by status
// settings, or a commit on the branch with HEAD moved back, keeps the
// worktree and its branch.
func TestTree_KeepsWhatCouldBeLost(t *testing.T) {
	ctx := context.Background()
	r := repo(t)
	if _, err := git(ctx, r, "config", "status.showUntrackedFiles", "no"); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(dir string) error{
		"untracked file": func(dir string) error { return os.WriteFile(filepath.Join(dir, "result.txt"), []byte("x\n"), 0o644) },
		"commit, then detached": func(dir string) error {
			if err := os.WriteFile(filepath.Join(dir, "c.txt"), []byte("c\n"), 0o644); err != nil {
				return err
			}
			for _, args := range [][]string{{"add", "c.txt"}, {"-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "-q", "-m", "c"}, {"checkout", "-q", "--detach", "HEAD~1"}} {
				if _, err := git(ctx, dir, args...); err != nil {
					return err
				}
			}
			return nil
		},
	} {
		tree, err := Add(ctx, r, "keep")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := git(context.Background(), r, "worktree", "remove", "--force", tree.Dir); err != nil {
				t.Error(err)
			}
		})
		if err := change(tree.Dir); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if note := tree.Finish(); !strings.Contains(note, tree.Dir) {
			t.Errorf("%s: note = %q; want the worktree kept", name, note)
		}
		if out, _ := git(ctx, r, "branch", "--list", tree.Branch); out == "" {
			t.Errorf("%s: the branch was deleted", name)
		}
	}
}

// TestAdd_FailedHookLeavesNothing: when a checkout hook fails, git keeps
// the new worktree and branch; Add removes both.
func TestAdd_FailedHookLeavesNothing(t *testing.T) {
	ctx := context.Background()
	r := repo(t)
	hook := filepath.Join(r, ".git", "hooks", "post-checkout")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Add(ctx, r, "hooked"); err == nil {
		t.Fatal("want the hook's failure")
	}
	if out, _ := git(ctx, r, "worktree", "list", "--porcelain"); strings.Count(out, "worktree ") != 1 {
		t.Errorf("worktrees left: %s", out)
	}
	if out, _ := git(ctx, r, "branch", "--list", "nib/*"); out != "" {
		t.Errorf("branches left: %s", out)
	}
}
