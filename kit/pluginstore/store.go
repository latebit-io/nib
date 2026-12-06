package pluginstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/kit/internal/filelock"
	"github.com/latebit-io/nib/kit/internal/userconfig"
)

// Store is the plugin store rooted at a directory.
type Store struct {
	root    string
	fetcher Fetcher
	mu      sync.Mutex
	reg     *Registry
}

// Option configures a [Store].
type Option func(*Store)

// WithFetcher sets the store's Fetcher in place of [DefaultFetcher].
func WithFetcher(f Fetcher) Option {
	return func(s *Store) { s.fetcher = f }
}

// EnvDir overrides where installed plugins are kept when set non-empty.
const EnvDir = brand.EnvPrefix + "PLUGINS_DIR"

// DefaultDir is where installed plugins are kept.
func DefaultDir() (string, error) {
	return userconfig.PathOr(EnvDir, "plugins")
}

// New opens the store at root, loading any registry.json.
func New(root string, opts ...Option) (*Store, error) {
	if root == "" {
		return nil, fmt.Errorf("pluginstore: empty store root")
	}
	s := &Store{root: root, fetcher: DefaultFetcher{}}
	for _, opt := range opts {
		opt(s)
	}
	reg, err := loadRegistry(s.registryPath())
	if err != nil {
		return nil, err
	}
	s.reg = reg
	return s, nil
}

func (s *Store) registryPath() string { return filepath.Join(s.root, "registry.json") }
func (s *Store) srcDir(id string) string {
	return filepath.Join(s.root, "store", id)
}

// ConvertedDir is the nib-native output directory for a plugin.
func (s *Store) ConvertedDir(id string) string { return filepath.Join(s.root, "converted", id) }

// DataDir is the plugin's persistent data directory.
func (s *Store) DataDir(id string) string { return filepath.Join(s.root, "data", id) }

// SourceDir is the raw fetched upstream plugin directory.
func (s *Store) SourceDir(id string) string { return s.srcDir(id) }

// InstallOptions tune an install.
type InstallOptions struct {
	// Name overrides the plugin name.
	Name string
	// Marketplace records the owning marketplace (empty for a direct
	// install).
	Marketplace string
	// Enabled sets the initial enabled state.
	Enabled bool
}

// Install fetches the plugin at src and records it.
func (s *Store) Install(ctx context.Context, src Source, opts InstallOptions) (InstalledPlugin, error) {
	if err := src.Validate(); err != nil {
		return InstalledPlugin{}, err
	}
	if src.Type == SourceLocal {
		// A local source path is recorded absolute.
		abs, err := filepath.Abs(src.Path)
		if err != nil {
			return InstalledPlugin{}, fmt.Errorf("pluginstore: resolve local source path: %w", err)
		}
		src.Path = abs
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	name := opts.Name
	// A manifest-less Claude Code plugin takes its listed name.
	if name == "" && src.Type == SourceClaudeCode {
		name, _, _ = strings.Cut(src.Plugin, "@")
	}
	st, err := s.fetchStaged(ctx, src, name)
	if err != nil {
		return InstalledPlugin{}, err
	}
	defer func() { _ = os.RemoveAll(st.cleanupRoot) }() // clears the staging tree; error dropped
	if err := st.rename(); err != nil {
		return InstalledPlugin{}, err
	}

	id, err := deriveID(opts.Marketplace, st.name)
	if err != nil {
		return InstalledPlugin{}, err
	}

	entry := InstalledPlugin{
		ID:          id,
		Name:        st.name,
		Marketplace: opts.Marketplace,
		Source:      src,
		Pin:         st.pin,
		Version:     st.version,
		Renamed:     st.renamed,
		Enabled:     opts.Enabled,
	}
	// A prior install's user state carries forward, Enabled included.
	if i := s.reg.pluginIndex(id); i >= 0 {
		prev := s.reg.Plugins[i]
		entry.Enabled = prev.Enabled
		entry.UserConfig = prev.UserConfig
		// Trust carries forward only for the same source.
		entry.Trusted = prev.Trusted && prev.Source == src
		if prev.Trusted && !entry.Trusted {
			// Revoked trust is saved before the new code lands.
			s.reg.Plugins[i].Trusted = false
			if err := s.reg.save(s.registryPath()); err != nil {
				s.reg.Plugins[i].Trusted = true // the file kept it
				return InstalledPlugin{}, err
			}
		}
	}

	if err := s.promoteInstall(id, st.name, st.version, st.dir); err != nil {
		return InstalledPlugin{}, err
	}
	s.reg.upsertPlugin(entry)
	if err := s.reg.save(s.registryPath()); err != nil {
		return InstalledPlugin{}, err
	}
	return entry, nil
}

// Update re-fetches plugin id and reports whether it changed.
func (s *Store) Update(ctx context.Context, id string) (changed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	i := s.reg.pluginIndex(id)
	if i < 0 {
		return false, fmt.Errorf("pluginstore: plugin %q not installed", id)
	}
	prev := s.reg.Plugins[i]

	st, err := s.fetchStaged(ctx, prev.Source, prev.Name)
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(st.cleanupRoot) }() // clears the staging tree; error dropped

	// An unchanged pin changes nothing; no pin always promotes.
	if st.pin != "" && st.pin == prev.Pin {
		return false, nil
	}
	if err := st.rename(); err != nil {
		return false, err
	}
	if err := s.promoteInstall(id, prev.Name, st.version, st.dir); err != nil {
		return false, err
	}
	prev.Pin = st.pin
	prev.Version = st.version
	prev.Renamed = st.renamed
	s.reg.Plugins[i] = prev
	if err := s.reg.save(s.registryPath()); err != nil {
		return false, err
	}
	return true, nil
}

// promoteInstall converts stagedDir, then swaps both trees into place.
func (s *Store) promoteInstall(id, name, version, stagedDir string) error {
	// The staged tree converts into a temporary converted tree.
	convParent := filepath.Join(s.root, "converted")
	if err := os.MkdirAll(convParent, 0o755); err != nil {
		return fmt.Errorf("pluginstore: create converted dir: %w", err)
	}
	tmpConv, err := os.MkdirTemp(convParent, ".staging-*")
	if err != nil {
		return fmt.Errorf("pluginstore: create converted staging dir: %w", err)
	}
	cleanupConv := true
	defer func() {
		if cleanupConv {
			_ = os.RemoveAll(tmpConv) // remove error dropped; the primary error is returned
		}
	}()
	if err := s.convertInto(id, name, version, stagedDir, tmpConv); err != nil {
		return err
	}

	// The source tree is promoted, then the converted one.
	if err := swapDir(stagedDir, s.srcDir(id)); err != nil {
		return err
	}
	if err := swapDir(tmpConv, s.ConvertedDir(id)); err != nil {
		return err
	}
	cleanupConv = false
	return nil
}

// Remove deletes plugin id's directories and its registry entry.
func (s *Store) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	i := s.reg.pluginIndex(id)
	if i < 0 {
		return nil
	}
	for _, dir := range []string{s.srcDir(id), s.ConvertedDir(id), s.DataDir(id)} {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("pluginstore: remove %s: %w", dir, err)
		}
	}
	s.reg.Plugins = slices.Delete(s.reg.Plugins, i, i+1)
	return s.reg.save(s.registryPath())
}

// SetEnabled toggles a plugin's enabled state and persists it.
func (s *Store) SetEnabled(id string, enabled bool) error {
	return s.mutatePlugin(id, func(p *InstalledPlugin) { p.Enabled = enabled })
}

// SetTrusted sets plugin id's trust grant and persists it.
func (s *Store) SetTrusted(id string, trusted bool) error {
	return s.mutatePlugin(id, func(p *InstalledPlugin) { p.Trusted = trusted })
}

// List returns the installed plugins, sorted by ID.
func (s *Store) List() []InstalledPlugin {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.reg.Plugins)
	slices.SortFunc(out, func(a, b InstalledPlugin) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Get returns id's ledger entry and whether it exists.
func (s *Store) Get(id string) (InstalledPlugin, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.reg.pluginIndex(id); i >= 0 {
		return s.reg.Plugins[i], true
	}
	return InstalledPlugin{}, false
}

// ActivePlugin describes an enabled plugin's converted component locations.
type ActivePlugin struct {
	// ID is the store key.
	ID string
	// Name is the plugin's manifest name.
	Name string
	// SkillsDir is the converted skills root (<converted>/skills).
	SkillsDir string
	// CommandsDir is the converted commands dir (<converted>/commands).
	CommandsDir string
	// AgentsDir is the converted subagent-definitions dir
	// (<converted>/agents).
	AgentsDir string
	// MCPConfigPath is the converted MCP config (<converted>/.mcp.json).
	MCPConfigPath string
	// LSPConfigPath is the converted language server list (<converted>/.lsp.json).
	LSPConfigPath string
	// OutputStylesDir is the converted output styles dir
	// (<converted>/output-styles).
	OutputStylesDir string
	// HooksConfigPath is the converted hooks config
	// (<converted>/hooks/hooks.json).
	HooksConfigPath string
	// Trusted reports whether the plugin's code may run.
	Trusted bool
}

// ActivePlugins returns enabled plugins' converted locations, sorted by ID.
func (s *Store) ActivePlugins() []ActivePlugin {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ActivePlugin
	for _, p := range s.reg.Plugins {
		if !p.Enabled {
			continue
		}
		conv := s.ConvertedDir(p.ID)
		out = append(out, ActivePlugin{
			ID:              p.ID,
			Name:            p.Name,
			SkillsDir:       filepath.Join(conv, "skills"),
			CommandsDir:     filepath.Join(conv, "commands"),
			AgentsDir:       filepath.Join(conv, "agents"),
			MCPConfigPath:   filepath.Join(conv, ".mcp.json"),
			LSPConfigPath:   filepath.Join(conv, ".lsp.json"),
			OutputStylesDir: filepath.Join(conv, "output-styles"),
			HooksConfigPath: filepath.Join(conv, "hooks", "hooks.json"),
			Trusted:         p.Trusted,
		})
	}
	slices.SortFunc(out, func(a, b ActivePlugin) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// mutatePlugin locks, applies fn to plugin id and saves.
func (s *Store) mutatePlugin(id string, fn func(*InstalledPlugin)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The registry is re-read under a cross-process lock.
	unlock, err := filelock.Lock(s.registryPath() + ".lock")
	if err != nil {
		return fmt.Errorf("pluginstore: lock registry: %w", err)
	}
	defer unlock()
	reg, err := loadRegistry(s.registryPath())
	if err != nil {
		return err
	}
	s.reg = reg
	i := s.reg.pluginIndex(id)
	if i < 0 {
		return fmt.Errorf("pluginstore: plugin %q not installed", id)
	}
	// A failed save restores the entry.
	prev := s.reg.Plugins[i]
	fn(&s.reg.Plugins[i])
	if err := s.reg.save(s.registryPath()); err != nil {
		s.reg.Plugins[i] = prev
		return err
	}
	return nil
}

// importReportName names the converted-tree file holding the conversion report.
const importReportName = "import-report.json"

// convertInto converts srcDir into dstDir and writes its report.
func (s *Store) convertInto(id, name, version, srcDir, dstDir string) error {
	srcAbs, err := filepath.Abs(s.srcDir(id))
	if err != nil {
		return fmt.Errorf("pluginstore: resolve source path: %w", err)
	}
	dataAbs, err := filepath.Abs(s.DataDir(id))
	if err != nil {
		return fmt.Errorf("pluginstore: resolve data path: %w", err)
	}
	vars := Vars{PluginRoot: srcAbs, PluginData: dataAbs}
	report, err := Convert(srcDir, dstDir, Manifest{Name: name, Version: version}, vars)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("pluginstore: marshal import report: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, importReportName), data, 0o644); err != nil {
		return fmt.Errorf("pluginstore: write import report: %w", err)
	}
	return nil
}

// ImportReport returns the conversion report saved for plugin id.
func (s *Store) ImportReport(id string) (ConvertReport, error) {
	data, err := os.ReadFile(filepath.Join(s.ConvertedDir(id), importReportName))
	if err != nil {
		return ConvertReport{}, fmt.Errorf("pluginstore: read import report for %q: %w", id, err)
	}
	var report ConvertReport
	if err := json.Unmarshal(data, &report); err != nil {
		return ConvertReport{}, fmt.Errorf("pluginstore: parse import report for %q: %w", id, err)
	}
	return report, nil
}

// staged is the result of a fetch into staging.
type staged struct {
	// cleanupRoot is the .staging-* directory the caller must remove.
	cleanupRoot string
	// dir is the plugin directory that gets promoted.
	dir     string
	pin     string
	name    string
	version string
	// renamed counts the mentions of Claude changed to nib.
	renamed int
}

// rename rebrands the staged copy unless written for nib.
func (st *staged) rename() error {
	_, err := os.Stat(filepath.Join(st.dir, nibManifestDir))
	switch {
	case err == nil:
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("pluginstore: %w", err)
	}
	st.renamed, err = rebrand(st.dir)
	return err
}

// fetchStaged stages src and resolves its name and version.
func (s *Store) fetchStaged(ctx context.Context, src Source, nameOverride string) (staged, error) {
	storeDir := filepath.Join(s.root, "store")
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		return staged{}, fmt.Errorf("pluginstore: create store dir: %w", err)
	}
	root, err := os.MkdirTemp(storeDir, ".staging-*")
	if err != nil {
		return staged{}, fmt.Errorf("pluginstore: create staging dir: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(root) // clears the staging tree; error dropped
		}
	}()

	pin, err := s.fetcher.Fetch(ctx, src, root)
	if err != nil {
		return staged{}, err
	}

	// A requested subdir must stay inside the fetched repo.
	dir := root
	if src.Subdir != "" {
		dir = filepath.Join(root, filepath.Clean(src.Subdir))
		if !withinDir(root, dir) {
			return staged{}, fmt.Errorf("pluginstore: subdir %q escapes the fetched repo", src.Subdir)
		}
	}

	name, version, err := resolveIdentity(dir, nameOverride)
	if err != nil {
		return staged{}, err
	}

	ok = true
	return staged{cleanupRoot: root, dir: dir, pin: pin, name: name, version: version}, nil
}

// resolveIdentity returns dir's plugin name and version; nameOverride wins.
func resolveIdentity(dir, nameOverride string) (name, version string, err error) {
	m, mErr := ReadManifest(dir)
	switch {
	case mErr == nil:
		name = m.Name
		version = m.Version
	case errors.Is(mErr, os.ErrNotExist):
		// Manifest-less plugin: acceptable only with an explicit name.
		if nameOverride == "" {
			return "", "", fmt.Errorf("pluginstore: plugin at %s has no manifest and no name was supplied", dir)
		}
	default:
		return "", "", mErr
	}
	if nameOverride != "" {
		name = nameOverride
	}
	if name == "" {
		return "", "", fmt.Errorf("pluginstore: could not determine plugin name at %s", dir)
	}
	return name, version, nil
}

// idSanitizer strips characters unsafe for a filesystem directory name.
var idSanitizer = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// idSeparator joins marketplace and plugin name in store ids.
const idSeparator = "__"

// deriveID builds the store key, "<marketplace>__<name>" for marketplace plugins.
func deriveID(marketplace, name string) (string, error) {
	nameID, err := sanitizeIDComponent("name", name)
	if err != nil {
		return "", err
	}
	if marketplace == "" {
		return nameID, nil
	}
	mktID, err := sanitizeIDComponent("marketplace", marketplace)
	if err != nil {
		return "", err
	}
	return mktID + idSeparator + nameID, nil
}

// sanitizeIDComponent makes raw filesystem-safe, rejecting empty or separator-bearing results.
func sanitizeIDComponent(kind, raw string) (string, error) {
	id := strings.Trim(idSanitizer.ReplaceAllString(raw, "-"), "-._")
	if id == "" {
		return "", fmt.Errorf("pluginstore: %s %q yields an empty store id", kind, raw)
	}
	if strings.Contains(id, idSeparator) {
		return "", fmt.Errorf("pluginstore: %s %q contains reserved separator %q", kind, raw, idSeparator)
	}
	return id, nil
}
