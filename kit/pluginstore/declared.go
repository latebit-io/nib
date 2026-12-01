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

// A manifest may declare a component beside or in place of its default
// location, as Claude Code reads it: hooks and mcpServers are loaded with
// the default file, skills are added, commands and agents replace.

// declaredItems splits what a manifest declares for a component into
// its items: the one thing, or each of a list.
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

// pluginPath resolves a path a manifest names to something that exists
// inside the plugin. Anything else is reported under kind, and "" returned.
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

// componentPaths returns where a component's files are read from: the
// directory named for its kind, and the paths the manifest declares,
// which stand beside that default (adds) or in its stead.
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

// markdownFile is one .md file of a component. within is where it sits
// under the directory it was found in, as a name prefix: "db-" for
// db/migrate.md, as Claude Code makes a subdirectory part of the name.
type markdownFile struct {
	path   string
	within string
}

// markdownFiles returns the .md files of paths: a file itself, and every
// one under a directory. A path that is not there is passed over: the
// default place is optional, and a declared one was checked.
func markdownFiles(paths []string) ([]markdownFile, error) {
	var files []markdownFile
	for _, root := range paths {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".md") {
				return err
			}
			// A file named by itself has no directory to be within.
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

// skillDirs returns the skill directories of paths: a path that holds a
// SKILL.md is one itself, any other is a directory of them.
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

// configSource is one JSON config of a component: a file's bytes, or an
// object written into the manifest (inline).
type configSource struct {
	name   string
	data   []byte
	inline bool
}

// configSources returns the configs loaded together for a component:
// def, its default file, when it is there, then each object or file the
// manifest declares. What cannot be used is reported under kind.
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
