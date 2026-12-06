package llmconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/ai/internal/atomicjson"
)

const (
	// DefaultBaseURL is the base URL when none is configured.
	DefaultBaseURL = "https://openrouter.ai/api/v1"
	// DefaultModel is the LLM model when nothing else is configured.
	DefaultModel = "google/gemini-3.8-flash"
	// DefaultKeyEnv names the API-key variable when api_key_env is unset.
	DefaultKeyEnv = "LLM_API_KEY"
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
	cfg := &Config{Profiles: make(map[string]Profile)}

	// Seed built-in profiles first — file configs merge on top.
	for name, p := range builtinProfiles {
		cfg.Profiles[name] = p
	}

	if g := loadFile(globalPath); g != nil {
		mergeConfigs(cfg, g)
	}
	if projectRoot != "" {
		if p := loadFile(projectConfigPath(projectRoot)); p != nil {
			mergeConfigs(cfg, p)
		}
	}

	return cfg, resolve(cfg)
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
		Profile:   "env",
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
		dp := dst.Profiles[name]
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
		dst.Profiles[name] = dp
	}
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
	cfg := loadFile(path)
	if cfg == nil {
		cfg = &Config{Profiles: make(map[string]Profile)}
	}

	cfg.Active = profile
	if modelID != "" {
		// A config with only `active` has nil Profiles.
		if cfg.Profiles == nil {
			cfg.Profiles = make(map[string]Profile)
		}
		p := cfg.Profiles[profile]
		p.Model = modelID
		cfg.Profiles[profile] = p
	}

	if err := atomicjson.Write(path, cfg, 0o755, 0o644); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	return nil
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
