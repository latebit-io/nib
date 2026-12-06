package pluginstore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// marketplacesSubdir holds fetched marketplace repositories under the store root.
const marketplacesSubdir = ".marketplaces"

func (s *Store) marketplaceDir(name string) (string, error) {
	id, err := deriveID("", name)
	if err != nil {
		return "", err
	}
	return filepath.Join(s.root, marketplacesSubdir, id), nil
}

// AddMarketplace fetches the marketplace at src and records it.
func (s *Store) AddMarketplace(ctx context.Context, src Source) (Marketplace, error) {
	if err := src.Validate(); err != nil {
		return Marketplace{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	root, dir, pin, err := s.fetchMarketplaceStaged(ctx, src)
	if err != nil {
		return Marketplace{}, err
	}
	defer func() { _ = os.RemoveAll(root) }() // clears the staging tree; error dropped

	mkt, err := ReadMarketplace(dir)
	if err != nil {
		return Marketplace{}, err
	}

	// The existing marketplace stays until the replacement lands.
	mktDir, err := s.marketplaceDir(mkt.Name)
	if err != nil {
		return Marketplace{}, err
	}
	if err := swapDir(dir, mktDir); err != nil {
		return Marketplace{}, err
	}

	ref := MarketplaceRef{Name: mkt.Name, Source: src, Pin: pin}
	if i := s.reg.marketplaceIndex(mkt.Name); i >= 0 {
		s.reg.Marketplaces[i] = ref
	} else {
		s.reg.Marketplaces = append(s.reg.Marketplaces, ref)
	}
	if err := s.reg.save(s.registryPath()); err != nil {
		return Marketplace{}, err
	}
	return mkt, nil
}

// ListMarketplaces returns the known marketplaces, sorted by name.
func (s *Store) ListMarketplaces() []MarketplaceRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.reg.Marketplaces)
	slices.SortFunc(out, func(a, b MarketplaceRef) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// InstallFromMarketplace installs pluginName from the added marketplace marketplaceName.
func (s *Store) InstallFromMarketplace(ctx context.Context, marketplaceName, pluginName string) (InstalledPlugin, error) {
	s.mu.Lock()
	if s.reg.marketplaceIndex(marketplaceName) < 0 {
		s.mu.Unlock()
		return InstalledPlugin{}, fmt.Errorf("pluginstore: marketplace %q not added", marketplaceName)
	}
	mktDir, err := s.marketplaceDir(marketplaceName)
	s.mu.Unlock()
	if err != nil {
		return InstalledPlugin{}, err
	}

	mkt, err := ReadMarketplace(mktDir)
	if err != nil {
		return InstalledPlugin{}, err
	}
	i := slices.IndexFunc(mkt.Plugins, func(e MarketplaceEntry) bool { return e.Name == pluginName })
	if i < 0 {
		return InstalledPlugin{}, fmt.Errorf("pluginstore: marketplace %q has no plugin %q", marketplaceName, pluginName)
	}
	entry := mkt.Plugins[i]

	src := entry.Source
	if src.Type == SourceLocal {
		// A catalog path must resolve inside the fetched marketplace.
		abs := filepath.Join(mktDir, filepath.Clean(src.Path))
		if !withinDir(mktDir, abs) {
			return InstalledPlugin{}, fmt.Errorf("pluginstore: plugin %q source path %q escapes marketplace %q", pluginName, src.Path, marketplaceName)
		}
		src.Path = abs
	}
	return s.Install(ctx, src, InstallOptions{
		Name:        entry.Name,
		Marketplace: marketplaceName,
		Enabled:     true,
	})
}

// fetchMarketplaceStaged fetches src into root, which the caller removes.
func (s *Store) fetchMarketplaceStaged(ctx context.Context, src Source) (root, dir, pin string, err error) {
	base := filepath.Join(s.root, marketplacesSubdir)
	if err = os.MkdirAll(base, 0o755); err != nil {
		return "", "", "", fmt.Errorf("pluginstore: create marketplaces dir: %w", err)
	}
	root, err = os.MkdirTemp(base, ".staging-*")
	if err != nil {
		return "", "", "", fmt.Errorf("pluginstore: create staging dir: %w", err)
	}
	pin, err = s.fetcher.Fetch(ctx, src, root)
	if err != nil {
		_ = os.RemoveAll(root) // best-effort staging cleanup; the fetch error is returned
		return "", "", "", err
	}
	dir = root
	if src.Subdir != "" {
		dir = filepath.Join(root, filepath.Clean(src.Subdir))
		if !withinDir(root, dir) {
			_ = os.RemoveAll(root) // best-effort staging cleanup; the subdir-escape error is returned
			return "", "", "", fmt.Errorf("pluginstore: marketplace subdir %q escapes the fetched repo", src.Subdir)
		}
	}
	return root, dir, pin, nil
}
