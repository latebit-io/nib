package pluginstore

import (
	"context"
	"fmt"

	"golang.org/x/mod/semver"
)

// EnsureBundled installs the host's own plugin ([SourceBundled]) named
// name, trusted, when none of that name is installed, and replaces its
// earlier copy when version is newer; installed says it did either.
func (s *Store) EnsureBundled(ctx context.Context, name, version string) (installed bool, err error) {
	first := true
	for _, p := range s.List() {
		if p.Name != name {
			continue
		}
		// A copy from elsewhere is the person's; and an older binary must
		// not take a newer one's plugin back.
		if p.Source.Type != SourceBundled || semver.Compare("v"+version, "v"+p.Version) <= 0 {
			return false, nil
		}
		first = false
	}
	p, err := s.Install(ctx, Source{Type: SourceBundled}, InstallOptions{Enabled: true})
	if err != nil {
		return false, fmt.Errorf("pluginstore: install bundled %s: %w", name, err)
	}
	if !first {
		return true, nil
	}
	if err := s.SetTrusted(p.ID, true); err != nil {
		return true, fmt.Errorf("pluginstore: trust bundled %s: %w", name, err)
	}
	return true, nil
}
