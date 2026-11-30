package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/latebit-io/nib/kit/mcp"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/pluginstore"
)

// memoryPlugin is the demarkus-memory plugin as nib ships it: the memory
// every demarkus plugin shares. `make sync-memory-plugin` refreshes it.
//
//go:embed all:memoryplugin
var memoryPlugin embed.FS

// bundledMemory returns the embedded plugin's files and its manifest.
func bundledMemory() (fs.FS, pluginstore.Manifest, error) {
	files, err := fs.Sub(memoryPlugin, "memoryplugin")
	if err != nil {
		return nil, pluginstore.Manifest{}, err
	}
	data, err := fs.ReadFile(files, ".claude-plugin/plugin.json")
	if err != nil {
		return nil, pluginstore.Manifest{}, fmt.Errorf("the bundled memory plugin has no manifest: %w", err)
	}
	manifest, err := pluginstore.ParseManifest(data)
	return files, manifest, err
}

// bundleFetcher supplies the plugin nib carries in itself; any other
// source goes to the store's own fetcher.
type bundleFetcher struct{ pluginstore.DefaultFetcher }

// Fetch implements [pluginstore.Fetcher].
func (b bundleFetcher) Fetch(ctx context.Context, src pluginstore.Source, dest string) (string, error) {
	if src.Type != pluginstore.SourceBundled {
		return b.DefaultFetcher.Fetch(ctx, src, dest)
	}
	files, _, err := bundledMemory()
	if err != nil {
		return "", err
	}
	return "", writeTree(files, dest)
}

// ensureMemory installs nib's bundled memory plugin when the person has
// none, brings nib's own copy up to this binary's, and sets it up. A
// failure is said and costs the session its memory only.
func ensureMemory(ctx context.Context) {
	if os.Getenv(envMemory) == "off" {
		return
	}
	if err := installMemory(ctx); err != nil {
		warn("memory plugin", err)
	}
}

// installMemory is [ensureMemory], with its failure returned.
func installMemory(ctx context.Context) error {
	store, err := pluginStore()
	if err != nil {
		return err
	}
	_, manifest, err := bundledMemory()
	if err != nil {
		return err
	}
	if err := store.EnsureBundled(ctx, manifest.Name, manifest.Version); err != nil {
		return err
	}
	p, ok := store.Get(manifest.Name)
	if !ok || p.Source.Type != pluginstore.SourceBundled || !p.Enabled || !p.Trusted {
		return nil // not nib's copy, or switched off: nothing of nib's to set up
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	helper := filepath.Join(home, ".demarkus", "bin", "demarkus-plugin")
	done := filepath.Join(store.DataDir(p.ID), "set-up")
	return setUpMemory(ctx, store.SourceDir(p.ID), helper, done, p.Version)
}

// memorySetupTimeout bounds the downloads of a first run.
const memorySetupTimeout = 10 * time.Minute

// setUpMemory runs what the plugin's MCP launcher runs before it serves:
// its bootstrap, then the helper's provision, so their downloads do not
// outlast the server's handshake. done records the version both finished for.
func setUpMemory(ctx context.Context, pluginDir, helper, done, version string) error {
	finished, err := os.ReadFile(done)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("set up memory: %w", err)
	}
	if _, err := os.Stat(helper); err == nil && string(finished) == version {
		return nil // set up for this version: the launcher's own check is quick
	}
	bootstrap := filepath.Join(pluginDir, "scripts", "bootstrap.sh")
	if _, err := os.Stat(bootstrap); err != nil {
		return nil // a plugin laid out otherwise sets itself up, in its launcher
	}
	fmt.Fprintln(os.Stderr, "nib: setting up memory; a first run downloads the demarkus programs")
	ctx, cancel := context.WithTimeout(ctx, memorySetupTimeout)
	defer cancel()
	for _, step := range [][]string{{"bash", bootstrap}, {helper, "provision"}} {
		cmd := exec.CommandContext(ctx, step[0], step[1:]...)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("set up memory: %s: %w", filepath.Base(step[0]), err)
		}
	}
	// Only now: a start after a failed step tries again.
	if err := os.MkdirAll(filepath.Dir(done), 0o755); err != nil {
		return fmt.Errorf("set up memory: %w", err)
	}
	if err := os.WriteFile(done, []byte(version), 0o644); err != nil {
		return fmt.Errorf("set up memory: %w", err)
	}
	return nil
}

// writeTree writes files into dir. Embedded files carry no mode, so
// scripts are made executable by their name: hooks and the MCP launcher
// are run directly.
func writeTree(files fs.FS, dir string) error {
	return fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dir, filepath.FromSlash(path))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := fs.ReadFile(files, path)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(path, ".sh") {
			mode = 0o755
		}
		return os.WriteFile(target, data, mode)
	})
}

// memoryServer is how the session names the bundled plugin's MCP server.
const memoryServer = "plugin_demarkus-memory_demarkus-memory"

// memoryReads are the memory tools that change nothing.
var memoryReads = []string{
	"mark_fetch", "mark_list", "mark_lookup", "mark_versions",
	"mark_graph", "mark_backlinks", "mark_explore", "mark_doctor",
}

// unaskedMemoryReads lets the approve mode pass the memory tools that
// only read: recalling is not asked about, recording is.
func unaskedMemoryReads(gate *permission.Gate) {
	for _, tool := range memoryReads {
		gate.Register(mcp.ToolName(memoryServer, tool), permission.Unasked)
	}
}
