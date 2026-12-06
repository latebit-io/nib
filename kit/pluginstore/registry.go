package pluginstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/latebit-io/nib/kit/internal/atomicfile"
)

// registryVersion is the schema version of registry.json.
const registryVersion = 1

// InstalledPlugin is one tracked plugin in the store ledger.
type InstalledPlugin struct {
	// ID is the store key and directory name.
	ID string `json:"id"`
	// Name is the plugin's manifest name.
	Name string `json:"name"`
	// Marketplace is the owning marketplace; empty for direct installs.
	Marketplace string `json:"marketplace,omitempty"`
	// Source locates the upstream plugin for re-sync.
	Source Source `json:"source"`
	// Pin is a git source's last fetched commit SHA.
	Pin string `json:"pin,omitempty"`
	// Version is the manifest version at last fetch, if any.
	Version string `json:"version,omitempty"`
	// Renamed counts mentions of Claude renamed at last fetch.
	Renamed int `json:"renamed,omitempty"`
	// Enabled reports whether the plugin's artifacts are active. Survives
	// re-sync.
	Enabled bool `json:"enabled"`
	// Trusted records user approval to run shell and hooks.
	Trusted bool `json:"trusted"`
	// UserConfig holds resolved values for the plugin's userConfig fields.
	UserConfig map[string]string `json:"userConfig,omitempty"`
}

// Registry is the persisted ledger of marketplaces and plugins.
type Registry struct {
	// Version is the on-disk schema version.
	Version int `json:"version"`
	// Marketplaces are the known marketplace sources, keyed by name.
	Marketplaces []MarketplaceRef `json:"marketplaces"`
	// Plugins are the installed plugins.
	Plugins []InstalledPlugin `json:"plugins"`
}

// MarketplaceRef records an added marketplace and how to re-fetch it.
type MarketplaceRef struct {
	// Name identifies the marketplace.
	Name string `json:"name"`
	// Source locates the marketplace repository/directory.
	Source Source `json:"source"`
	// Pin is a git source's last fetched commit SHA.
	Pin string `json:"pin,omitempty"`
}

// loadRegistry reads path, returning an empty registry when missing.
func loadRegistry(path string) (*Registry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Registry{Version: registryVersion}, nil
		}
		return nil, fmt.Errorf("pluginstore: read registry %s: %w", path, err)
	}
	var r Registry
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("pluginstore: parse registry %s: %w", path, err)
	}
	if r.Version == 0 {
		r.Version = registryVersion
	}
	// A registry from a newer nib is refused.
	if r.Version > registryVersion {
		return nil, fmt.Errorf("pluginstore: registry %s is version %d, newer than supported %d; upgrade nib", path, r.Version, registryVersion)
	}
	return &r, nil
}

// save writes the registry to path atomically.
func (r *Registry) save(path string) error {
	r.Version = registryVersion
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("pluginstore: marshal registry: %w", err)
	}
	if err := atomicfile.Write(path, data, 0o700, 0o600); err != nil {
		return fmt.Errorf("pluginstore: save registry: %w", err)
	}
	return nil
}

// pluginIndex returns the index of plugin id, or -1.
func (r *Registry) pluginIndex(id string) int {
	return slices.IndexFunc(r.Plugins, func(p InstalledPlugin) bool { return p.ID == id })
}

// marketplaceIndex returns the index of marketplace n, or -1.
func (r *Registry) marketplaceIndex(n string) int {
	return slices.IndexFunc(r.Marketplaces, func(m MarketplaceRef) bool { return m.Name == n })
}

// upsertPlugin inserts p or wholly replaces its ID's entry.
func (r *Registry) upsertPlugin(p InstalledPlugin) {
	if i := r.pluginIndex(p.ID); i >= 0 {
		r.Plugins[i] = p
		return
	}
	r.Plugins = append(r.Plugins, p)
}
