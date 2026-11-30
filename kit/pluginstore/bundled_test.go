package pluginstore

import (
	"testing"
)

// TestEnsureBundled: the host's plugin is installed and trusted once,
// replaced only by a newer version, keeps the person's switches, and
// never touches a plugin of the same name from elsewhere.
func TestEnsureBundled(t *testing.T) {
	t.Parallel()
	bundle := t.TempDir()
	fetcher := &fakeFetcher{srcDir: bundle}
	store, err := New(t.TempDir(), WithFetcher(fetcher))
	if err != nil {
		t.Fatal(err)
	}
	ensure := func(version string) InstalledPlugin {
		t.Helper()
		writePlugin(t, bundle, "memory", version)
		if _, err := store.EnsureBundled(t.Context(), "memory", version); err != nil {
			t.Fatal(err)
		}
		p, ok := store.Get("memory")
		if !ok {
			t.Fatal("the bundled plugin is not installed")
		}
		return p
	}

	if p := ensure("1.2.0"); p.Version != "1.2.0" || !p.Enabled || !p.Trusted || p.Source.Type != SourceBundled {
		t.Errorf("first install = %+v; want 1.2.0, enabled, trusted, bundled", p)
	}
	// The person's switches survive a newer version.
	if err := store.SetTrusted("memory", false); err != nil {
		t.Fatal(err)
	}
	if err := store.SetEnabled("memory", false); err != nil {
		t.Fatal(err)
	}
	if p := ensure("1.10.0"); p.Version != "1.10.0" || p.Enabled || p.Trusted {
		t.Errorf("update = %+v; want 1.10.0, still disabled and not trusted", p)
	}
	// An older host starting later does not take the plugin back.
	if p := ensure("1.9.0"); p.Version != "1.10.0" {
		t.Errorf("after an older host = %+v; want 1.10.0 kept", p)
	}

	// A copy from somewhere else is the person's: never replaced.
	theirs := t.TempDir()
	writePlugin(t, theirs, "memory", "0.5.0")
	fetcher.srcDir = theirs
	if _, err := store.Install(t.Context(), LocalSource(theirs), InstallOptions{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	fetcher.srcDir = bundle
	if p := ensure("2.0.0"); p.Version != "0.5.0" || p.Trusted {
		t.Errorf("after the person's own install = %+v; want their 0.5.0, not trusted by the host", p)
	}
}
