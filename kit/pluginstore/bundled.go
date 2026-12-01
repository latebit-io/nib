package pluginstore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/mod/semver"
)

// EnsureBundled installs the host's own plugin ([SourceBundled]) named
// name, trusted, when none of that name is installed, and replaces its
// earlier copy when version is newer. A copy from elsewhere is left alone.
func (s *Store) EnsureBundled(ctx context.Context, name, version string) error {
	first := true
	for _, p := range s.List() {
		if p.Name != name {
			continue
		}
		// A copy from elsewhere is the person's; and an older binary must
		// not take a newer one's plugin back. One not yet renamed is redone.
		_, err := os.Stat(filepath.Join(s.SourceDir(p.ID), claudeManifestDir))
		renamed := err != nil
		if p.Source.Type != SourceBundled || renamed && semver.Compare("v"+version, "v"+p.Version) <= 0 {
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
