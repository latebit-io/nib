package pluginstore

import (
	"context"
	"fmt"

	"golang.org/x/mod/semver"
)

// EnsureBundled installs or upgrades the host's own plugin ([SourceBundled]).
func (s *Store) EnsureBundled(ctx context.Context, name, version string) error {
	first := true
	for _, p := range s.List() {
		if p.Name != name {
			continue
		}
		// Keeps a copy from elsewhere, or one not older.
		if p.Source.Type != SourceBundled || semver.Compare("v"+version, "v"+p.Version) <= 0 {
			return nil
		}
		first = false
	}
	p, err := s.Install(ctx, Source{Type: SourceBundled}, InstallOptions{Enabled: true})
	if err != nil {
		return fmt.Errorf("pluginstore: install bundled %s: %w", name, err)
	}
	if !first {
		return nil
	}
	if err := s.SetTrusted(p.ID, true); err != nil {
		return fmt.Errorf("pluginstore: trust bundled %s: %w", name, err)
	}
	return nil
}
