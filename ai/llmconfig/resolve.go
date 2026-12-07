package llmconfig

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/ai/internal/atomicjson"
	"github.com/latebit-io/nib/ai/internal/filelock"
)

const (
	// DefaultBaseURL is the base URL when none is configured.
	DefaultBaseURL = "https://openrouter.ai/api/v1"
	// DefaultModel is the LLM model when nothing else is configured.
	DefaultModel = "google/gemini-3.8-flash"
	// DefaultKeyEnv names the API-key variable when api_key_env is unset.
	DefaultKeyEnv = "LLM_API_KEY"
	// EnvProfile names a configuration that no profile supplies.
	EnvProfile = "env"
)

// builtinProfiles are always available; config files can override them.
var builtinProfiles = map[string]Profile{
	"openrouter": {
		BaseURL:       "https://openrouter.ai/api/v1",
		Model:         "google/gemini-3.8-flash",
		APIKeyEnv:     "OPENROUTER_API_KEY",
		PromptCaching: ptrBool(true),
	},
	"gemini": {
		BaseURL:   "https://generativelanguage.googleapis.com/v1beta/openai",
		Model:     "gemini-3.8-flash",
		APIKeyEnv: "GEMINI_API_KEY",
	},
	"minimax": {
		BaseURL:   "https://api.minimax.io/v1",
		Model:     "MiniMax-M3",
		APIKeyEnv: "MINIMAX_API_KEY",
	},
	"fugu": {
		// Sakana AI's Fugu: OpenAI-compatible, models "fugu" and "fugu-ultra".
		BaseURL:   "https://api.sakana.ai/v1",
		Model:     "fugu",
		APIKeyEnv: "SAKANA_API_KEY",
	},
	"chatgpt": {
		BaseURL:       "https://chatgpt.com/backend-api/codex",
		Model:         "gpt-6.1-sol",
		OAuthProvider: "openai",
	},
	"copilot": {
		BaseURL:       "https://api.githubcopilot.com/v1",
		Model:         "gpt-6.1-sol",
		OAuthProvider: "copilot",
	},
	"anthropic": {
		BaseURL:       "https://api.anthropic.com",
		Model:         "claude-sonnet-5-5",
		APIKeyEnv:     "ANTHROPIC_API_KEY",
		PromptCaching: ptrBool(true),
	},
}

// builtinFallbackOrder is the priority for auto-selecting a built-in profile.
var builtinFallbackOrder = []string{"anthropic", "fugu", "gemini", "minimax", "openrouter"}

// ptrBool returns a pointer to a bool value.
func ptrBool(b bool) *bool { return &b }

// Resolve loads and merges the LLM configuration's layers.
func Resolve(projectRoot string) (*Config, *Resolved) {
	return resolveWithPaths(GlobalConfigPath(), projectRoot)
}

// resolveWithPaths is Resolve with an explicit global config path.
func resolveWithPaths(globalPath, projectRoot string) (*Config, *Resolved) {
	cfg := globalLayers(globalPath)
	if projectRoot == "" {
		return cfg, resolve(cfg)
	}
	project, err := readProject(projectRoot)
	if err != nil {
		slog.Warn("llmconfig: cannot read the project config", "root", projectRoot, "err", err)
	}
	if project.cfg != nil {
		// Untrusted, the file cannot route credentials.
		if !trusted(globalPath, project) {
			withhold(cfg, project.cfg)
		}
		mergeConfigs(cfg, project.cfg)
	}
	return cfg, resolve(cfg)
}

// globalLayers is the built-in profiles under the global file.
func globalLayers(globalPath string) *Config {
	cfg := &Config{Profiles: make(map[string]Profile)}
	for name, p := range builtinProfiles {
		cfg.Profiles[name] = p
	}
	if g := loadFile(globalPath); g != nil {
		mergeConfigs(cfg, g)
	}
	return cfg
}

// ResolveProfile resolves the named profile from a merged Config.
func ResolveProfile(cfg *Config, name string) *Resolved {
	p, ok := cfg.Profiles[name]
	if !ok {
		return nil
	}
	r := &Resolved{BaseURL: DefaultBaseURL, Model: DefaultModel}
	applyProfile(r, p, name)
	signIn := p.signInOnly()
	if !signIn {
		resolveKey(r)
	}
	applyEnv(r, signIn)
	return r
}

// signInOnly reports a profile that authenticates by sign-in alone.
func (p Profile) signInOnly() bool {
	return p.OAuthProvider != "" && p.APIKeyEnv == ""
}

// resolveKey reads the key: LLM_API_KEY, else the profile's variable.
func resolveKey(r *Resolved) {
	if r.APIKeyEnv == "" {
		r.APIKeyEnv = DefaultKeyEnv
	}
	r.apiKey = os.Getenv(r.APIKeyEnv)
	if v := os.Getenv("LLM_API_KEY"); v != "" {
		r.APIKeyEnv = DefaultKeyEnv
		r.apiKey = v
	}
}

// applyEnv applies environment overrides, effort only for sign-in profiles.
func applyEnv(r *Resolved, signIn bool) {
	if v := os.Getenv("LLM_EFFORT"); v != "" {
		r.Effort = v
	}
	if signIn {
		return
	}
	if v := os.Getenv("LLM_BASE_URL"); v != "" {
		r.BaseURL = v
	}
	if v := os.Getenv("LLM_MODEL"); v != "" {
		r.Model = v
	}
}

// applyProfile overlays p onto r and records its name.
func applyProfile(r *Resolved, p Profile, name string) {
	r.Profile = name
	if p.BaseURL != "" {
		r.BaseURL = p.BaseURL
	}
	if p.Model != "" {
		r.Model = p.Model
	}
	if p.APIKeyEnv != "" {
		r.APIKeyEnv = p.APIKeyEnv
	}
	r.PromptCaching = p.PromptCaching != nil && *p.PromptCaching
	r.OAuthProvider = p.OAuthProvider
	r.Effort = p.Effort
	r.API = p.API
}

// resolve converts a merged Config into a Resolved.
func resolve(cfg *Config) *Resolved {
	r := &Resolved{
		BaseURL:   DefaultBaseURL,
		Model:     DefaultModel,
		APIKeyEnv: DefaultKeyEnv,
		Profile:   EnvProfile,
	}

	signIn := false
	if cfg.Active != "" {
		if p, ok := cfg.Profiles[cfg.Active]; ok {
			signIn = p.signInOnly()
			applyProfile(r, p, cfg.Active)
		} else {
			slog.Warn("llmconfig: active profile not found", "profile", cfg.Active)
		}
	}

	if !signIn {
		resolveKey(r)
		// Without key or OAuth, try built-in profiles in order.
		if r.apiKey == "" && r.OAuthProvider == "" {
			for _, name := range builtinFallbackOrder {
				p, ok := cfg.Profiles[name]
				if !ok {
					continue
				}
				if key := os.Getenv(p.APIKeyEnv); key != "" {
					applyProfile(r, p, name)
					r.apiKey = key
					break
				}
			}
		}
	}
	applyEnv(r, signIn)

	return r
}

// loadFile parses one config file; nil on any error.
func loadFile(path string) *Config {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("llmconfig: cannot read config", "path", path, "err", err)
		}
		return nil
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		slog.Warn("llmconfig: invalid config JSON", "path", path, "err", err)
		return nil
	}
	return &cfg
}

// mergeConfigs overlays src onto dst, merging profiles by name.
func mergeConfigs(dst, src *Config) {
	if src.Active != "" {
		dst.Active = src.Active
	}
	if dst.Profiles == nil {
		dst.Profiles = make(map[string]Profile)
	}
	for name, sp := range src.Profiles {
		dst.Profiles[name] = mergeProfile(dst.Profiles[name], sp)
	}
}

// mergeProfile returns dp with sp's set fields over it.
func mergeProfile(dp, sp Profile) Profile {
	if sp.BaseURL != "" {
		dp.BaseURL = sp.BaseURL
	}
	if sp.Model != "" {
		dp.Model = sp.Model
	}
	if sp.APIKeyEnv != "" {
		dp.APIKeyEnv = sp.APIKeyEnv
	}
	if sp.PromptCaching != nil {
		dp.PromptCaching = sp.PromptCaching
	}
	if sp.OAuthProvider != "" {
		dp.OAuthProvider = sp.OAuthProvider
	}
	if sp.API != "" {
		dp.API = sp.API
	}
	if sp.Effort != "" {
		dp.Effort = sp.Effort
	}
	return dp
}

// SaveSelection persists active profile and model to global config.
func SaveSelection(profile, modelID string) error {
	path := GlobalConfigPath()
	if path == "" {
		return fmt.Errorf("cannot resolve global config path")
	}
	return saveSelectionToPath(path, profile, modelID)
}

// saveSelectionToPath is the testable implementation of SaveSelection.
func saveSelectionToPath(path, profile, modelID string) error {
	target, err := realPath(path)
	if err != nil {
		return err
	}
	// Saves through any path to the file take turns.
	unlock, err := filelock.Lock(target + ".lock")
	if err != nil {
		// The file's own refusal, if any, is named first.
		_, refused := fileMode(target)
		return errors.Join(refused, fmt.Errorf("lock config: %w", err))
	}
	defer unlock()
	// The mode is read under the lock.
	mode, err := fileMode(target)
	if err != nil {
		return err
	}
	doc := map[string]json.RawMessage{}
	switch data, err := os.ReadFile(target); {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return fmt.Errorf("read config: %w", err)
	default:
		if doc, err = parseDoc(data); err != nil {
			return fmt.Errorf("config %s %w and was left as it is", target, err)
		}
	}
	if err := setField(doc, "active", profile); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	if modelID != "" {
		if err := setModel(doc, profile, modelID); err != nil {
			return fmt.Errorf("config %s %w and was left as it is", target, err)
		}
	}
	if err := atomicjson.Write(target, doc, 0o755, mode); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	return nil
}

// fileMode is target's mode, 0644 if missing, or a refusal.
func fileMode(target string) (os.FileMode, error) {
	info, err := os.Stat(target)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return 0o644, nil
	case err != nil:
		return 0, fmt.Errorf("read config: %w", err)
	case !info.Mode().IsRegular():
		return 0, fmt.Errorf("config %s is not a regular file and was left as it is", target)
	case info.Mode().Perm()&0o200 == 0:
		return 0, fmt.Errorf("config %s is read-only and was left as it is", target)
	}
	return info.Mode().Perm(), nil
}

// realPath is path, or the file a link there names.
func realPath(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("config %s is a link that cannot be followed and was left as it is: %w", path, err)
	}
	return target, nil
}

// parseDoc decodes a config file, keeping fields unknown to Config.
func parseDoc(data []byte) (map[string]json.RawMessage, error) {
	doc := map[string]json.RawMessage{}
	// An empty file is a config with nothing set.
	if len(bytes.TrimSpace(data)) == 0 {
		return doc, nil
	}
	var probe json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, fmt.Errorf("is not valid JSON (%w)", err)
	}
	var cfg Config
	if err := cmp.Or(json.Unmarshal(data, &doc), json.Unmarshal(data, &cfg)); err != nil {
		return nil, fmt.Errorf("does not read as a config (%w)", err)
	}
	// A file holding null decodes to a nil map.
	if doc == nil {
		return map[string]json.RawMessage{}, nil
	}
	// A key given twice is refused, whatever its case.
	if err := once(data, "", true); err != nil {
		return nil, err
	}
	return doc, once(doc[fieldKey(doc, "profiles")], " as a profile", false)
}

// once refuses a JSON object naming one key twice.
func once(object []byte, what string, fold bool) error {
	names, err := keys(object)
	if err != nil {
		return fmt.Errorf("does not read as a config (%w)", err)
	}
	seen := map[string]bool{}
	for _, name := range names {
		key := name
		if fold {
			key = strings.Map(lowest, name)
		}
		if seen[key] {
			return fmt.Errorf("gives %q%s more than once", name, what)
		}
		seen[key] = true
	}
	return nil
}

// lowest returns the lowest rune that r folds to.
func lowest(r rune) rune {
	for {
		next := unicode.SimpleFold(r)
		if next <= r {
			return next
		}
		r = next
	}
}

// keys returns a JSON object's names, in the document's order.
func keys(object []byte) ([]string, error) {
	dec := json.NewDecoder(bytes.NewReader(object))
	// Anything but an object has no names.
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, nil
	}
	var names []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("unexpected %v where a name belongs", tok)
		}
		names = append(names, name)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
	}
	return names, nil
}

// setModel sets profile's model inside doc's profiles.
func setModel(doc map[string]json.RawMessage, profile, modelID string) error {
	key := fieldKey(doc, "profiles")
	profiles := map[string]json.RawMessage{}
	if raw, ok := doc[key]; ok {
		if err := json.Unmarshal(raw, &profiles); err != nil {
			return fmt.Errorf("has unreadable profiles (%w)", err)
		}
	}
	// "profiles": null decodes to a nil map.
	if profiles == nil {
		profiles = map[string]json.RawMessage{}
	}
	fields := map[string]json.RawMessage{}
	if raw, ok := profiles[profile]; ok {
		if err := once(raw, " in profile "+profile, true); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			return fmt.Errorf("has an unreadable profile %s (%w)", profile, err)
		}
	}
	// A profile set to null decodes to a nil map.
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	if err := setField(fields, "model", modelID); err != nil {
		return err
	}
	// A profile's name is matched exactly, letter case included.
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	profiles[profile] = raw
	delete(doc, key)
	return setField(doc, "profiles", profiles)
}

// fieldKey returns m's key for name, whatever its case.
func fieldKey(m map[string]json.RawMessage, name string) string {
	for key := range m {
		if strings.EqualFold(key, name) {
			return key
		}
	}
	return name
}

// setField sets m's field name to value, encoded as JSON.
func setField(m map[string]json.RawMessage, name string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m[fieldKey(m, name)] = raw
	return nil
}

// ResolveNamed resolves the named profile as sessions start on it.
func ResolveNamed(cfg *Config, name string) *Resolved {
	p, ok := cfg.Profiles[name]
	if !ok {
		return nil
	}
	r := &Resolved{BaseURL: DefaultBaseURL, Model: DefaultModel}
	applyProfile(r, p, name)
	signIn := p.signInOnly()
	if !signIn {
		if r.APIKeyEnv == "" {
			r.APIKeyEnv = DefaultKeyEnv
		}
		r.apiKey = os.Getenv(r.APIKeyEnv)
		// With LLM_BASE_URL set, LLM_API_KEY goes with it.
		if shared := os.Getenv(DefaultKeyEnv); shared != "" && os.Getenv("LLM_BASE_URL") != "" {
			r.APIKeyEnv, r.apiKey = DefaultKeyEnv, shared
		}
	}
	applyEnv(r, signIn)
	return r
}

// GlobalConfigPath returns llm.json in the product's directory.
func GlobalConfigPath() string {
	dir, err := brand.ConfigDir()
	if err != nil {
		slog.Warn("llmconfig: cannot resolve the config dir", "err", err)
		return ""
	}
	return filepath.Join(dir, "llm.json")
}

// projectConfigPath returns <projectRoot>/.project/llm.json.
func projectConfigPath(projectRoot string) string {
	return filepath.Join(projectRoot, ".project", "llm.json")
}
