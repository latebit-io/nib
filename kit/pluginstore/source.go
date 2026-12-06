package pluginstore

import (
	"fmt"
	"os"
	"strings"
)

// SourceType is how a plugin or marketplace is located.
type SourceType string

const (
	// SourceLocal is a path on the local filesystem.
	SourceLocal SourceType = "local"
	// SourceGit is a clone-able git repository.
	SourceGit SourceType = "git"
	// SourceGitHub is a github.com repository named "owner/repo".
	SourceGitHub SourceType = "github"
	// SourceNPM is an npm package.
	SourceNPM SourceType = "npm"
	// SourceBundled is a plugin the host program carries.
	SourceBundled SourceType = "bundled"
	// SourceClaudeCode is a plugin copied from Claude Code's store.
	SourceClaudeCode SourceType = "claude-code"
)

// Source locates a plugin or marketplace.
type Source struct {
	// Type selects which of the remaining fields are meaningful.
	Type SourceType `json:"type"`
	// Path is the filesystem path for [SourceLocal].
	Path string `json:"path,omitempty"`
	// Repo is the "owner/repo" identifier for [SourceGitHub].
	Repo string `json:"repo,omitempty"`
	// URL is the clone URL for [SourceGit].
	URL string `json:"url,omitempty"`
	// Subdir restricts the plugin to a git repository's subdirectory.
	Subdir string `json:"subdir,omitempty"`
	// Ref is the branch, tag or commit checked out.
	Ref string `json:"ref,omitempty"`
	// Package is the npm package name for [SourceNPM].
	Package string `json:"package,omitempty"`
	// Registry overrides the default npm registry for [SourceNPM].
	Registry string `json:"registry,omitempty"`
	// Plugin is the <name>@<marketplace> for [SourceClaudeCode].
	Plugin string `json:"plugin,omitempty"`
}

// LocalSource returns a [SourceLocal] for path.
func LocalSource(path string) Source { return Source{Type: SourceLocal, Path: path} }

// GitSource returns a [SourceGit] for url at ref.
func GitSource(url, ref string) Source { return Source{Type: SourceGit, URL: url, Ref: ref} }

// GitHubSource returns a [SourceGitHub] for "owner/repo" at ref.
func GitHubSource(repo, ref string) Source {
	return Source{Type: SourceGitHub, Repo: repo, Ref: ref}
}

// Validate checks that the fields Type requires are present.
func (s Source) Validate() error {
	switch s.Type {
	case SourceLocal:
		if s.Path == "" {
			return fmt.Errorf("pluginstore: local source missing path")
		}
	case SourceGit:
		if s.URL == "" {
			return fmt.Errorf("pluginstore: git source missing url")
		}
	case SourceGitHub:
		if s.Repo == "" {
			return fmt.Errorf("pluginstore: github source missing repo")
		}
		// Repo must be exactly two non-empty segments, "owner/repo".
		parts := strings.Split(s.Repo, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return fmt.Errorf("pluginstore: github source repo %q must be owner/repo", s.Repo)
		}
	case SourceNPM:
		if s.Package == "" {
			return fmt.Errorf("pluginstore: npm source missing package")
		}
	case SourceClaudeCode:
		if s.Plugin == "" {
			return fmt.Errorf("pluginstore: claude-code source missing plugin")
		}
	case SourceBundled:
	case "":
		return fmt.Errorf("pluginstore: source missing type")
	default:
		return fmt.Errorf("pluginstore: unknown source type %q", s.Type)
	}
	// A URL with a leading dash is rejected.
	if strings.HasPrefix(s.URL, "-") {
		return fmt.Errorf("pluginstore: source url %q must not start with '-'", s.URL)
	}
	if strings.HasPrefix(s.Ref, "-") {
		return fmt.Errorf("pluginstore: source ref %q must not start with '-'", s.Ref)
	}
	return nil
}

// gitURL returns the clone URL; a non-git type errors.
func (s Source) gitURL() (string, error) {
	switch s.Type {
	case SourceGit:
		return s.URL, nil
	case SourceGitHub:
		return "https://github.com/" + s.Repo + ".git", nil
	default:
		return "", fmt.Errorf("pluginstore: source type %q is not a git source", s.Type)
	}
}

// String returns a short description for logs and `/plugin`.
func (s Source) String() string {
	switch s.Type {
	case SourceLocal:
		return "local:" + s.Path
	case SourceGit:
		return gitRefString("git:"+s.URL, s.Ref)
	case SourceGitHub:
		return gitRefString("github:"+s.Repo, s.Ref)
	case SourceNPM:
		if s.Registry != "" {
			return fmt.Sprintf("npm:%s@%s (%s)", s.Package, s.Ref, s.Registry)
		}
		return "npm:" + s.Package
	case SourceClaudeCode:
		return "claude-code:" + s.Plugin
	default:
		return string(s.Type)
	}
}

func gitRefString(base, ref string) string {
	if ref == "" {
		return base
	}
	return base + "@" + ref
}

// ParseSource reads a plugin source from one command-line word.
func ParseSource(s string) (Source, error) {
	if s == "~" || strings.HasPrefix(s, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return Source{}, fmt.Errorf("pluginstore: resolve home dir: %w", err)
		}
		s = home + strings.TrimPrefix(s, "~")
	}
	s = os.ExpandEnv(s)
	// An existing path wins over the other forms.
	if _, err := os.Stat(s); err == nil {
		return LocalSource(s), nil
	}
	switch {
	case strings.Contains(s, "://"), strings.HasPrefix(s, "git@"):
		return GitSource(s, ""), nil
	case strings.HasPrefix(s, "."), strings.HasPrefix(s, "/"):
		return LocalSource(s), nil
	case strings.Count(s, "/") == 1 && !strings.Contains(s, " "):
		return GitHubSource(s, ""), nil
	}
	return Source{}, fmt.Errorf("pluginstore: cannot tell what %q is (use a path, owner/repo, or a git URL)", s)
}
