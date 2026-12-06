package pluginstore

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Fetcher fetches a [Source] into dest, returning its pin.
type Fetcher interface {
	Fetch(ctx context.Context, src Source, dest string) (pin string, err error)
}

// DefaultFetcher fetches by [Source.Type] with the built-in fetchers.
type DefaultFetcher struct{}

// Fetch implements [Fetcher].
func (DefaultFetcher) Fetch(ctx context.Context, src Source, dest string) (string, error) {
	if err := src.Validate(); err != nil {
		return "", err
	}
	switch src.Type {
	case SourceLocal:
		return "", copyTree(src.Path, dest)
	case SourceGit, SourceGitHub:
		return gitFetch(ctx, src, dest)
	case SourceNPM:
		return "", fmt.Errorf("pluginstore: npm sources are not supported yet")
	case SourceClaudeCode:
		p, ok, err := findClaudePlugin(src.Plugin)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", fmt.Errorf("pluginstore: Claude Code no longer has %s", src.Plugin)
		}
		return p.Version, copyTree(p.Dir, dest)
	default:
		return "", fmt.Errorf("pluginstore: cannot fetch source type %q", src.Type)
	}
}

// gitFetch clones src into dest, returning the checked-out SHA.
func gitFetch(ctx context.Context, src Source, dest string) (string, error) {
	url, err := src.gitURL()
	if err != nil {
		return "", err
	}

	if src.Ref == "" {
		if out, err := runGit(ctx, "", "clone", "--depth", "1", "--", url, dest); err != nil {
			return "", fmt.Errorf("pluginstore: git clone %s: %w: %s", url, err, out)
		}
	} else {
		if out, err := runGit(ctx, "", "clone", "--", url, dest); err != nil {
			return "", fmt.Errorf("pluginstore: git clone %s: %w: %s", url, err, out)
		}
		if out, err := runGit(ctx, dest, "checkout", "--detach", "--end-of-options", src.Ref); err != nil {
			return "", fmt.Errorf("pluginstore: git checkout %s: %w: %s", src.Ref, err, out)
		}
	}

	sha, err := runGit(ctx, dest, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("pluginstore: resolve HEAD in %s: %w: %s", dest, err, sha)
	}
	return strings.TrimSpace(sha), nil
}

// runGit runs git in dir, returning its combined output.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// copyTree copies src into dst, keeping modes; symlinks become files.
func copyTree(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("pluginstore: stat %s: %w", src, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("pluginstore: local source %s is not a directory", src)
	}
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		return copyFile(path, target, fi.Mode().Perm())
	})
}

// copyFile copies a single regular file, creating parent directories.
func copyFile(src, dst string, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }() // close error dropped
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close() // close error dropped
		return err
	}
	return out.Close()
}
