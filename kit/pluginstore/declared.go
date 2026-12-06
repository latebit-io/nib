package pluginstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Declared hooks, mcpServers, skills join defaults; commands, agents replace.

// declaredItems splits declared into one item or a list's.
func declaredItems(declared json.RawMessage) []json.RawMessage {
	if len(declared) == 0 {
		return nil
	}
	var list []json.RawMessage
	if json.Unmarshal(declared, &list) == nil {
		return list
	}
	return []json.RawMessage{declared}
}

// pluginPath resolves rel inside the plugin, or reports it.
func pluginPath(src, kind, rel string, report *ConvertReport) string {
	clean := filepath.Clean(filepath.FromSlash(rel))
	full := filepath.Join(src, clean)
	if rel == "" || !filepath.IsLocal(clean) || !withinDir(src, full) {
		report.add(kind, rel, "not a path inside the plugin; skipped")
		return ""
	}
	if _, err := os.Stat(full); err != nil {
		report.add(kind, rel, "named by the manifest but missing; skipped")
		return ""
	}
	return full
}

// componentPaths returns the default directory, declared paths, or both.
func componentPaths(src, kind string, declared json.RawMessage, adds bool, report *ConvertReport) []string {
	items := declaredItems(declared)
	var paths []string
	if adds || len(items) == 0 {
		paths = append(paths, filepath.Join(src, kind))
	}
	for _, item := range items {
		var rel string
		if json.Unmarshal(item, &rel) != nil {
			report.add(kind, manifestName, "declared as other than a path; not read")
			continue
		}
		if full := pluginPath(src, kind, rel, report); full != "" && !slices.Contains(paths, full) {
			paths = append(paths, full)
		}
	}
	return paths
}

// markdownFile is a component's .md file and name prefix.
type markdownFile struct {
	path   string
	within string
}

// markdownFiles returns .md files under paths, skipping missing paths.
func markdownFiles(paths []string) ([]markdownFile, error) {
	var files []markdownFile
	for _, root := range paths {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".md") {
				return err
			}
			// A file named by itself gets no within prefix.
			rel := "."
			if path != root {
				if rel, err = filepath.Rel(root, filepath.Dir(path)); err != nil {
					return err
				}
			}
			within := ""
			if rel != "." {
				within = strings.ReplaceAll(filepath.ToSlash(rel), "/", "-") + "-"
			}
			files = append(files, markdownFile{path: path, within: within})
			return nil
		})
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("pluginstore: %w", err)
		}
	}
	return files, nil
}

// skillDirs returns each path holding SKILL.md, or its subdirectories.
func skillDirs(paths []string) ([]string, error) {
	var dirs []string
	for _, path := range paths {
		if _, err := os.Stat(filepath.Join(path, "SKILL.md")); err == nil {
			dirs = append(dirs, path)
			continue
		}
		entries, err := os.ReadDir(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("pluginstore: read skills dir: %w", err)
		}
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join(path, e.Name()))
			}
		}
	}
	return dirs, nil
}

// configSource is a component's JSON, from file or manifest.
type configSource struct {
	name   string
	data   []byte
	inline bool
}

// configSources returns def when present, then each declared config.
func configSources(src, kind, def string, declared json.RawMessage, report *ConvertReport) ([]configSource, error) {
	var out []configSource
	var read []string
	load := func(full string) error {
		if slices.Contains(read, full) {
			return nil
		}
		read = append(read, full)
		rel, err := filepath.Rel(src, full)
		if err != nil {
			rel = full
		}
		if info, err := os.Stat(full); err == nil && info.IsDir() {
			report.add(kind, filepath.ToSlash(rel), "a directory, not a config file; skipped")
			return nil
		}
		data, err := os.ReadFile(full)
		if errors.Is(err, os.ErrNotExist) {
			return nil // the default file is optional
		}
		if err != nil {
			return fmt.Errorf("pluginstore: read %s: %w", kind, err)
		}
		out = append(out, configSource{name: filepath.ToSlash(rel), data: data})
		return nil
	}
	if err := load(filepath.Join(src, def)); err != nil {
		return nil, err
	}
	for _, item := range declaredItems(declared) {
		var rel string
		var object map[string]json.RawMessage
		switch {
		case json.Unmarshal(item, &rel) == nil:
			if full := pluginPath(src, kind, rel, report); full != "" {
				if err := load(full); err != nil {
					return nil, err
				}
			}
		case json.Unmarshal(item, &object) == nil:
			out = append(out, configSource{name: manifestName, data: item, inline: true})
		default:
			report.add(kind, manifestName, "neither a config nor a path; skipped")
		}
	}
	return out, nil
}
