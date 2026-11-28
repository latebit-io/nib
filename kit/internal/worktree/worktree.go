// Package worktree gives a subagent a git worktree of its own: the
// project at its last commit, on a new branch, removed afterwards unless
// the agent left changes there.
package worktree

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/kit/proc"
)

// timeout bounds each git command.
const timeout = time.Minute

// Tree is one worktree, made by [Add].
type Tree struct {
	// Dir is the worktree's directory; Branch is the branch it is on.
	Dir, Branch string
	repo, base  string // base: the commit it started from
}

// Add creates a worktree of the repository at repo, at its HEAD, on a
// new branch named after name. It lives in the user cache directory, so
// the project's own searches never walk into it.
func Add(ctx context.Context, repo, name string) (*Tree, error) {
	base, err := git(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, fmt.Errorf("worktree: %w", err)
	}
	parent := filepath.Join(cache, brand.ConfigDirName, "worktrees")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, fmt.Errorf("worktree: %w", err)
	}
	slug := clean(name) + "-" + strings.ToLower(rand.Text()[:8])
	t := &Tree{
		Dir:    filepath.Join(parent, filepath.Base(repo)+"-"+slug),
		Branch: "nib/" + slug,
		repo:   repo,
		base:   base,
	}
	if _, err := git(ctx, repo, "worktree", "add", "-b", t.Branch, t.Dir, base); err != nil {
		// A failing checkout hook leaves both behind, holding nobody's work yet.
		return nil, errors.Join(err, t.discard())
	}
	return t, nil
}

// discard removes the worktree and its branch, whichever exist, for a
// worktree no agent has used.
func (t *Tree) discard() error {
	ctx := context.Background()
	var errs []error
	if _, err := os.Stat(t.Dir); err == nil {
		if _, err := git(ctx, t.repo, "worktree", "remove", "--force", t.Dir); err != nil {
			errs = append(errs, fmt.Errorf("worktree left at %s: %w", t.Dir, err))
		}
	}
	if _, err := git(ctx, t.repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+t.Branch); err == nil {
		if _, err := git(ctx, t.repo, "branch", "-D", t.Branch); err != nil {
			errs = append(errs, fmt.Errorf("branch %s left: %w", t.Branch, err))
		}
	}
	return errors.Join(errs...)
}

// Finish removes the worktree and its branch when nothing in it changed,
// and keeps both otherwise. It returns where the changes are, or "".
func (t *Tree) Finish() string {
	// The run may be over or cancelled; the worktree still has to be dealt with.
	ctx := context.Background()
	// Untracked files count whatever the repository's status settings say.
	status, statusErr := git(ctx, t.Dir, "status", "--porcelain", "--untracked-files=all")
	head, headErr := git(ctx, t.Dir, "rev-parse", "HEAD")
	err := errors.Join(statusErr, headErr)
	// Detached, or on another branch, its branch may hold commits HEAD does not.
	ref, refErr := git(ctx, t.Dir, "symbolic-ref", "-q", "HEAD")
	onBranch := refErr == nil && ref == "refs/heads/"+t.Branch
	if err == nil && status == "" && head == t.base && onBranch {
		_, err = git(ctx, t.repo, "worktree", "remove", t.Dir)
		if err == nil {
			if _, branchErr := git(ctx, t.repo, "branch", "-D", t.Branch); branchErr != nil {
				slog.Warn("worktree: branch left behind", "branch", t.Branch, "err", branchErr)
			}
			return ""
		}
	}
	if err != nil {
		slog.Warn("worktree: kept, since it could not be checked or removed", "dir", t.Dir, "err", err)
	}
	return fmt.Sprintf("The agent's worktree is kept at %s, on branch %s. Review it, merge what you want, then remove it: git worktree remove %s && git branch -D %s",
		t.Dir, t.Branch, t.Dir, t.Branch)
}

// clean makes name fit a branch and a directory: lowercase letters,
// digits and dashes.
func clean(name string) string {
	out := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(name))
	return cmp.Or(strings.Trim(out, "-"), "agent")
}

// git runs one git command in dir, without a shell, and returns its
// output trimmed; an error carries what git said.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	res := proc.Exec(ctx, proc.Command{Name: "git", Args: append([]string{"-C", dir}, args...), Timeout: timeout})
	out := strings.TrimSpace(res.Output)
	switch {
	case res.StartErr != nil:
		return "", fmt.Errorf("git %s: %w", args[0], res.StartErr)
	case res.ExitCode != 0:
		return "", fmt.Errorf("git %s: exit %d: %s", args[0], res.ExitCode, out)
	}
	return out, nil
}
