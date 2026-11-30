package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/mcp"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/pluginstore"
)

// TestBundledMemory: the embedded plugin installs whole from the binary:
// its scripts executable, its MCP server, commands and hooks all there.
func TestBundledMemory(t *testing.T) {
	t.Parallel()
	_, manifest, err := bundledMemory()
	if err != nil || manifest.Name != "demarkus-memory" || manifest.Version == "" {
		t.Fatalf("bundledMemory = %+v, %v; want demarkus-memory with a version", manifest, err)
	}
	store, err := pluginstore.New(t.TempDir(), pluginstore.WithFetcher(bundleFetcher{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureBundled(t.Context(), manifest.Name, manifest.Version); err != nil {
		t.Fatal(err)
	}
	p, ok := store.Get(manifest.Name)
	if !ok || p.Version != manifest.Version || !p.Trusted {
		t.Fatalf("installed = %+v, %v; want version %s, trusted", p, ok, manifest.Version)
	}
	launcher := filepath.Join(store.SourceDir(p.ID), "scripts", "mcp-launch.sh")
	if info, err := os.Stat(launcher); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("MCP launcher: %v, %v; want it executable", info, err)
	}
	report, err := store.ImportReport(p.ID)
	if err != nil || len(report.Commands) == 0 || len(report.MCPServers) != 1 {
		t.Errorf("import report = %+v, %v; want its commands and one MCP server", report, err)
	}
	// Its guidance, write checks and nudges are all hooks.
	for _, ev := range []string{"SessionStart", "PreToolUse", "PostToolUse", "UserPromptSubmit", "Stop"} {
		if !slices.Contains(report.Hooks, ev) {
			t.Errorf("hooks = %v; want %s among them", report.Hooks, ev)
		}
	}
}

// TestUnaskedMemoryReads: in the approve mode with nobody to ask, a
// memory read runs and a memory write is refused. The names are the
// ones the bundled plugin's server gets.
func TestUnaskedMemoryReads(t *testing.T) {
	t.Parallel()
	_, manifest, err := bundledMemory()
	if err != nil {
		t.Fatal(err)
	}
	if want := "plugin_" + manifest.Name + "_demarkus-memory"; memoryServer != want {
		t.Fatalf("memoryServer = %q; want %q, from the bundled manifest and its .mcp.json", memoryServer, want)
	}
	gate := permission.New()
	gate.SetMode(permission.Approve)
	unaskedMemoryReads(gate)
	for tool, wantBlock := range map[string]bool{"mark_fetch": false, "mark_lookup": false, "mark_publish": true, "mark_append": true} {
		res, err := gate.Hooks().BeforeToolCall(t.Context(), kit.BeforeToolCallInput{CallID: tool, Name: mcp.ToolName(memoryServer, tool), Args: `{}`})
		if err != nil || res.Block != wantBlock {
			t.Errorf("%s = %+v, %v; want blocked %v", tool, res, err, wantBlock)
		}
	}
}

// TestSetUpMemory: the bootstrap and the helper's provision run on a
// first start, again after a step failed and after an update, and not
// on an ordinary start.
func TestSetUpMemory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	helper, ran := filepath.Join(dir, "bin", "helper"), filepath.Join(dir, "ran")
	done, fail := filepath.Join(dir, "data", "set-up"), filepath.Join(dir, "fail")
	// The bootstrap installs a helper that records what it is asked, and
	// fails while the file fail exists.
	script := "#!/bin/sh\nmkdir -p '" + filepath.Dir(helper) + "'\n" +
		"printf '#!/bin/sh\\necho \"$1\" >> %s\\n[ ! -e %s ]\\n' '" + ran + "' '" + fail + "' > '" + helper + "'\nchmod +x '" + helper + "'\n"
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scripts", "bootstrap.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fail, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		version string
		before  func()
		wantErr bool
		wantRan int // times provision has run so far
	}{
		{name: "a first start whose provision fails", version: "1.0.0", wantErr: true, wantRan: 1},
		{name: "the next start tries again", version: "1.0.0", before: func() {
			if err := os.Remove(fail); err != nil {
				t.Fatal(err)
			}
		}, wantRan: 2},
		{name: "an ordinary start", version: "1.0.0", wantRan: 2},
		{name: "after an update", version: "1.1.0", wantRan: 3},
	} {
		if tc.before != nil {
			tc.before()
		}
		err := setUpMemory(t.Context(), dir, helper, done, tc.version)
		if (err != nil) != tc.wantErr {
			t.Fatalf("%s: err = %v; want an error: %v", tc.name, err, tc.wantErr)
		}
		data, rerr := os.ReadFile(ran)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if got := strings.Count(string(data), "provision\n"); got != tc.wantRan {
			t.Errorf("%s: provision has run %d times; want %d", tc.name, got, tc.wantRan)
		}
	}
	// A plugin with no bootstrap is left to set itself up.
	if err := setUpMemory(t.Context(), t.TempDir(), filepath.Join(t.TempDir(), "none"), filepath.Join(t.TempDir(), "set-up"), "1.0.0"); err != nil {
		t.Errorf("a plugin laid out otherwise: %v; want nothing done", err)
	}
}
