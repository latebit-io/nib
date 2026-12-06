package pluginstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// manifestName and marketplaceName are a manifest directory's files.
const (
	manifestName    = "plugin.json"
	marketplaceName = "marketplace.json"
)

// manifestDirs lists manifest directories: nib's, then Claude Code's.
var manifestDirs = []string{nibManifestDir, claudeManifestDir}

// manifestFile finds name in dir's [manifestDirs], defaulting to nib's.
func manifestFile(dir, name string) string {
	for _, sub := range manifestDirs {
		path := filepath.Join(dir, sub, name)
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	return filepath.Join(dir, nibManifestDir, name)
}

// Manifest is the part of plugin.json nib reads.
type Manifest struct {
	// Name is the plugin's kebab-case identifier (required by CC).
	Name string `json:"name"`
	// Version is an optional semantic version.
	Version string `json:"version,omitempty"`
	// DisplayName is the human-readable name; falls back to Name.
	DisplayName string `json:"displayName,omitempty"`
	// Description is the one-line summary shown in plugin listings.
	Description string `json:"description,omitempty"`
}

// ParseManifest decodes a plugin.json body and requires a name.
func ParseManifest(data []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("pluginstore: parse plugin manifest: %w", err)
	}
	if m.Name == "" {
		return Manifest{}, fmt.Errorf("pluginstore: plugin manifest missing required \"name\"")
	}
	if _, err := deriveID("", m.Name); err != nil {
		return Manifest{}, fmt.Errorf("pluginstore: plugin manifest: %w", err)
	}
	return m, nil
}

// ReadManifest reads and parses pluginDir's plugin.json.
func ReadManifest(pluginDir string) (Manifest, error) {
	path := manifestFile(pluginDir, manifestName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Manifest{}, fmt.Errorf("pluginstore: no manifest at %s: %w", path, os.ErrNotExist)
		}
		return Manifest{}, fmt.Errorf("pluginstore: read manifest %s: %w", path, err)
	}
	return ParseManifest(data)
}

// Marketplace is the part of marketplace.json nib reads.
type Marketplace struct {
	// Name identifies the marketplace.
	Name string `json:"name"`
	// Description is an optional summary.
	Description string `json:"description,omitempty"`
	// Plugins is the catalog of member plugins.
	Plugins []MarketplaceEntry `json:"plugins"`
}

// MarketplaceEntry is one plugin listed in a marketplace catalog.
type MarketplaceEntry struct {
	// Name is the plugin identifier within the marketplace.
	Name string `json:"name"`
	// Description is an optional summary.
	Description string `json:"description,omitempty"`
	// Version is an optional pin shown in listings.
	Version string `json:"version,omitempty"`
	// Source locates the plugin.
	Source Source `json:"source"`
}

// ccSourceObject is the object form of a marketplace source.
type ccSourceObject struct {
	Source   string `json:"source"`
	Repo     string `json:"repo"`
	URL      string `json:"url"`
	Path     string `json:"path"`
	Ref      string `json:"ref"`
	Package  string `json:"package"`
	Version  string `json:"version"`
	Registry string `json:"registry"`
}

// entryAlias decodes a MarketplaceEntry with Source left raw.
type entryAlias struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Version     string          `json:"version"`
	Source      json.RawMessage `json:"source"`
}

// UnmarshalJSON decodes an entry, normalizing "source" into a [Source].
func (e *MarketplaceEntry) UnmarshalJSON(data []byte) error {
	var a entryAlias
	if err := json.Unmarshal(data, &a); err != nil {
		return fmt.Errorf("pluginstore: parse marketplace entry: %w", err)
	}
	e.Name = a.Name
	e.Description = a.Description
	e.Version = a.Version
	if a.Name == "" {
		return fmt.Errorf("pluginstore: marketplace entry missing name")
	}
	if len(a.Source) == 0 {
		return fmt.Errorf("pluginstore: marketplace entry %q missing source", a.Name)
	}

	// String form → relative local path within the marketplace repo.
	var asString string
	if err := json.Unmarshal(a.Source, &asString); err == nil {
		e.Source = LocalSource(asString)
	} else {
		var obj ccSourceObject
		if err := json.Unmarshal(a.Source, &obj); err != nil {
			return fmt.Errorf("pluginstore: parse source for entry %q: %w", a.Name, err)
		}
		src, err := sourceFromCC(obj)
		if err != nil {
			return fmt.Errorf("pluginstore: entry %q: %w", a.Name, err)
		}
		e.Source = src
	}
	// An invalid source fails the parse.
	if err := e.Source.Validate(); err != nil {
		return fmt.Errorf("pluginstore: entry %q: %w", a.Name, err)
	}
	return nil
}

// sourceFromCC maps a CC source object onto a normalized [Source].
func sourceFromCC(obj ccSourceObject) (Source, error) {
	switch obj.Source {
	case "github":
		return Source{Type: SourceGitHub, Repo: obj.Repo, Ref: obj.Ref}, nil
	case "url", "git":
		return Source{Type: SourceGit, URL: obj.URL, Ref: obj.Ref}, nil
	case "git-subdir":
		return Source{Type: SourceGit, URL: obj.URL, Subdir: obj.Path, Ref: obj.Ref}, nil
	case "npm":
		return Source{Type: SourceNPM, Package: obj.Package, Ref: obj.Version, Registry: obj.Registry}, nil
	case "local", "":
		// A path-only object is a local source.
		if obj.Path == "" {
			return Source{}, fmt.Errorf("local source missing path")
		}
		return LocalSource(obj.Path), nil
	default:
		return Source{}, fmt.Errorf("unknown source kind %q", obj.Source)
	}
}

// ParseMarketplace decodes a marketplace.json body.
func ParseMarketplace(data []byte) (Marketplace, error) {
	var m Marketplace
	if err := json.Unmarshal(data, &m); err != nil {
		return Marketplace{}, fmt.Errorf("pluginstore: parse marketplace: %w", err)
	}
	if m.Name == "" {
		return Marketplace{}, fmt.Errorf("pluginstore: marketplace missing required \"name\"")
	}
	if _, err := deriveID("", m.Name); err != nil {
		return Marketplace{}, fmt.Errorf("pluginstore: marketplace: %w", err)
	}
	return m, nil
}

// ReadMarketplace reads a catalog's marketplace.json ([manifestDirs]).
func ReadMarketplace(repoDir string) (Marketplace, error) {
	path := manifestFile(repoDir, marketplaceName)
	data, err := os.ReadFile(path)
	if err != nil {
		return Marketplace{}, fmt.Errorf("pluginstore: read marketplace %s: %w", path, err)
	}
	return ParseMarketplace(data)
}
