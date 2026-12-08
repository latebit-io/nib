package llmconfig

import (
	"errors"
	"fmt"
	"github.com/latebit-io/nib/ai/llm"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/latebit-io/nib/ai/brand"
)

type resolveTestCase struct {
	name        string
	globalJSON  string
	projectJSON string
	trusted     bool // the project file is approved
	env         map[string]string
	wantProfile string
	wantBaseURL string
	wantModel   string
	wantKeyEnv  string
	wantHas     bool
	wantCaching bool
}

var resolveTests = []resolveTestCase{
	{
		name:        "defaults only",
		wantProfile: "env",
		wantBaseURL: DefaultBaseURL,
		wantModel:   DefaultModel,
		wantKeyEnv:  DefaultKeyEnv,
		wantHas:     false,
	},
	{
		name:        "env vars only",
		env:         map[string]string{"LLM_API_KEY": "sk-test", "LLM_MODEL": "gpt-4o"},
		wantProfile: "env",
		wantBaseURL: DefaultBaseURL,
		wantModel:   "gpt-4o",
		wantKeyEnv:  DefaultKeyEnv,
		wantHas:     true,
	},
	{
		name: "global file sets profile",
		globalJSON: `{
				"profiles": {
					"openrouter": {
						"base_url": "https://openrouter.ai/api/v1",
						"model": "anthropic/claude-sonnet-4",
						"api_key_env": "OR_KEY"
					}
				},
				"active": "openrouter"
			}`,
		env:         map[string]string{"OR_KEY": "or-secret"},
		wantProfile: "openrouter",
		wantBaseURL: "https://openrouter.ai/api/v1",
		wantModel:   "anthropic/claude-sonnet-4",
		wantKeyEnv:  "OR_KEY",
		wantHas:     true,
		wantCaching: true, // inherited from builtin openrouter profile
	},
	{
		name: "project overrides global active",
		globalJSON: `{
				"profiles": {
					"openrouter": {"model": "gpt-4o", "api_key_env": "OR_KEY"},
					"glm": {"base_url": "https://glm.example/v4", "model": "glm-5", "api_key_env": "GLM_KEY"}
				},
				"active": "openrouter"
			}`,
		projectJSON: `{"active": "glm"}`,
		env:         map[string]string{"GLM_KEY": "glm-secret"},
		wantProfile: "glm",
		wantBaseURL: "https://glm.example/v4",
		wantModel:   "glm-5",
		wantKeyEnv:  "GLM_KEY",
		wantHas:     true,
	},
	{
		name:    "project adds new profile",
		trusted: true,
		globalJSON: `{
				"profiles": {"base": {"model": "gpt-4o"}},
				"active": "base"
			}`,
		projectJSON: `{
				"profiles": {"local": {"base_url": "http://localhost:11434/v1", "model": "llama3", "api_key_env": "LOCAL_KEY"}},
				"active": "local"
			}`,
		env:         map[string]string{"LOCAL_KEY": "unused"},
		wantProfile: "local",
		wantBaseURL: "http://localhost:11434/v1",
		wantModel:   "llama3",
		wantKeyEnv:  "LOCAL_KEY",
		wantHas:     true,
	},
	{
		name: "env vars override profile",
		globalJSON: `{
				"profiles": {"p": {"base_url": "https://example.com", "model": "m1", "api_key_env": "P_KEY"}},
				"active": "p"
			}`,
		env:         map[string]string{"P_KEY": "p-secret", "LLM_MODEL": "override-model", "LLM_BASE_URL": "https://override.com"},
		wantProfile: "p",
		wantBaseURL: "https://override.com",
		wantModel:   "override-model",
		wantKeyEnv:  "P_KEY",
		wantHas:     true,
	},
	{
		name: "LLM_API_KEY overrides api_key_env",
		globalJSON: `{
				"profiles": {"p": {"api_key_env": "CUSTOM_KEY"}},
				"active": "p"
			}`,
		env:         map[string]string{"CUSTOM_KEY": "custom", "LLM_API_KEY": "direct"},
		wantProfile: "p",
		wantBaseURL: DefaultBaseURL,
		wantModel:   DefaultModel,
		wantKeyEnv:  DefaultKeyEnv,
		wantHas:     true,
	},
	{
		name:        "partial project config inherits defaults",
		trusted:     true,
		projectJSON: `{"profiles": {"p": {"model": "tiny"}}, "active": "p"}`,
		env:         map[string]string{"LLM_API_KEY": "key"},
		wantProfile: "p",
		wantBaseURL: DefaultBaseURL,
		wantModel:   "tiny",
		wantKeyEnv:  DefaultKeyEnv,
		wantHas:     true,
	},
	{
		name:        "malformed JSON skipped",
		globalJSON:  `{bad json`,
		env:         map[string]string{"LLM_API_KEY": "key"},
		wantProfile: "env",
		wantBaseURL: DefaultBaseURL,
		wantModel:   DefaultModel,
		wantKeyEnv:  DefaultKeyEnv,
		wantHas:     true,
	},
	{
		name:        "active profile not found warns and uses defaults",
		globalJSON:  `{"active": "nonexistent"}`,
		wantProfile: "env",
		wantBaseURL: DefaultBaseURL,
		wantModel:   DefaultModel,
		wantKeyEnv:  DefaultKeyEnv,
		wantHas:     false,
	},
	{
		name:        "GEMINI_API_KEY auto-fallback with no config",
		env:         map[string]string{"GEMINI_API_KEY": "gem-key"},
		wantProfile: "gemini",
		wantBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		wantModel:   "gemini-3.8-flash",
		wantKeyEnv:  "GEMINI_API_KEY",
		wantHas:     true,
	},
	{
		name:        "MINIMAX_API_KEY auto-fallback with no config",
		env:         map[string]string{"MINIMAX_API_KEY": "mm-key"},
		wantProfile: "minimax",
		wantBaseURL: "https://api.minimax.io/v1",
		wantModel:   "MiniMax-M3",
		wantKeyEnv:  "MINIMAX_API_KEY",
		wantHas:     true,
	},
	{
		name:        "SAKANA_API_KEY auto-fallback with no config",
		env:         map[string]string{"SAKANA_API_KEY": "sk-key"},
		wantProfile: "fugu",
		wantBaseURL: "https://api.sakana.ai/v1",
		wantModel:   "fugu",
		wantKeyEnv:  "SAKANA_API_KEY",
		wantHas:     true,
	},
	{
		name:        "SAKANA_API_KEY preferred over GEMINI_API_KEY in fallback",
		env:         map[string]string{"SAKANA_API_KEY": "sk-key", "GEMINI_API_KEY": "gem-key"},
		wantProfile: "fugu",
		wantBaseURL: "https://api.sakana.ai/v1",
		wantModel:   "fugu",
		wantKeyEnv:  "SAKANA_API_KEY",
		wantHas:     true,
	},
	{
		name:        "MINIMAX_API_KEY preferred over OPENROUTER_API_KEY in fallback",
		env:         map[string]string{"MINIMAX_API_KEY": "mm-key", "OPENROUTER_API_KEY": "or-key"},
		wantProfile: "minimax",
		wantBaseURL: "https://api.minimax.io/v1",
		wantModel:   "MiniMax-M3",
		wantKeyEnv:  "MINIMAX_API_KEY",
		wantHas:     true,
	},
	{
		name:        "OPENROUTER_API_KEY auto-fallback with no config",
		env:         map[string]string{"OPENROUTER_API_KEY": "or-key"},
		wantProfile: "openrouter",
		wantBaseURL: "https://openrouter.ai/api/v1",
		wantModel:   "google/gemini-3.8-flash",
		wantKeyEnv:  "OPENROUTER_API_KEY",
		wantHas:     true,
		wantCaching: true,
	},
	{
		name:        "GEMINI_API_KEY preferred over MINIMAX_API_KEY in fallback",
		env:         map[string]string{"GEMINI_API_KEY": "gem-key", "MINIMAX_API_KEY": "mm-key"},
		wantProfile: "gemini",
		wantBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		wantModel:   "gemini-3.8-flash",
		wantKeyEnv:  "GEMINI_API_KEY",
		wantHas:     true,
	},
	{
		name:        "GEMINI_API_KEY preferred over OPENROUTER_API_KEY in fallback",
		env:         map[string]string{"GEMINI_API_KEY": "gem-key", "OPENROUTER_API_KEY": "or-key"},
		wantProfile: "gemini",
		wantBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		wantModel:   "gemini-3.8-flash",
		wantKeyEnv:  "GEMINI_API_KEY",
		wantHas:     true,
	},
	{
		name:        "LLM_API_KEY takes precedence over auto-fallback",
		env:         map[string]string{"LLM_API_KEY": "llm-key", "GEMINI_API_KEY": "gem-key"},
		wantProfile: "env",
		wantBaseURL: DefaultBaseURL,
		wantModel:   DefaultModel,
		wantKeyEnv:  DefaultKeyEnv,
		wantHas:     true,
	},
	{
		name: "file config overrides built-in gemini profile",
		globalJSON: `{
				"profiles": {
					"gemini": {
						"model": "gemini-2.5-pro"
					}
				},
				"active": "gemini"
			}`,
		env:         map[string]string{"GEMINI_API_KEY": "gem-key"},
		wantProfile: "gemini",
		wantBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		wantModel:   "gemini-2.5-pro",
		wantKeyEnv:  "GEMINI_API_KEY",
		wantHas:     true,
	},
	{
		name: "fallback keeps LLM_BASE_URL and LLM_MODEL overrides",
		env: map[string]string{
			"GEMINI_API_KEY": "gem-key",
			"LLM_BASE_URL":   "https://override.example/v1",
			"LLM_MODEL":      "override-model",
		},
		wantProfile: "gemini",
		wantBaseURL: "https://override.example/v1",
		wantModel:   "override-model",
		wantKeyEnv:  "GEMINI_API_KEY",
		wantHas:     true,
	},
	{
		name: "fallback uses file-overridden built-in profile when no active profile",
		globalJSON: `{
				"profiles": {
					"gemini": {
						"model": "gemini-2.5-pro"
					}
				}
			}`,
		env:         map[string]string{"GEMINI_API_KEY": "gem-key"},
		wantProfile: "gemini",
		wantBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		wantModel:   "gemini-2.5-pro",
		wantKeyEnv:  "GEMINI_API_KEY",
		wantHas:     true,
	},
	{
		name: "prompt_caching enabled via active profile",
		globalJSON: `{
				"profiles": {
					"custom": {
						"model": "test-model",
						"api_key_env": "C_KEY",
						"prompt_caching": true
					}
				},
				"active": "custom"
			}`,
		env:         map[string]string{"C_KEY": "key"},
		wantProfile: "custom",
		wantBaseURL: DefaultBaseURL,
		wantModel:   "test-model",
		wantKeyEnv:  "C_KEY",
		wantHas:     true,
		wantCaching: true,
	},
	{
		name: "prompt_caching explicitly disabled overrides builtin",
		globalJSON: `{
				"profiles": {
					"openrouter": {
						"prompt_caching": false
					}
				},
				"active": "openrouter"
			}`,
		env:         map[string]string{"OPENROUTER_API_KEY": "or-key"},
		wantProfile: "openrouter",
		wantBaseURL: "https://openrouter.ai/api/v1",
		wantModel:   "google/gemini-3.8-flash",
		wantKeyEnv:  "OPENROUTER_API_KEY",
		wantHas:     true,
		wantCaching: false,
	},
	{
		name: "fallback clears prompt_caching from rejected active profile",
		globalJSON: `{
				"profiles": {
					"nocreds": {
						"api_key_env": "MISSING_KEY",
						"prompt_caching": true
					}
				},
				"active": "nocreds"
			}`,
		env:         map[string]string{"GEMINI_API_KEY": "gem-key"},
		wantProfile: "gemini",
		wantBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		wantModel:   "gemini-3.8-flash",
		wantKeyEnv:  "GEMINI_API_KEY",
		wantHas:     true,
		wantCaching: false, // gemini has no prompt_caching; must not inherit from rejected profile
	},
	{
		name: "project config enables prompt_caching on profile",
		projectJSON: `{
				"profiles": {
					"gemini": {
						"prompt_caching": true
					}
				},
				"active": "gemini"
			}`,
		env:         map[string]string{"GEMINI_API_KEY": "gem-key"},
		wantProfile: "gemini",
		wantBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		wantModel:   "gemini-3.8-flash",
		wantKeyEnv:  "GEMINI_API_KEY",
		wantHas:     true,
		wantCaching: true,
	},
	{
		name: "untrusted project profile is dropped",
		globalJSON: `{
				"profiles": {"base": {"model": "gpt-4o"}},
				"active": "base"
			}`,
		projectJSON: `{
				"profiles": {"local": {"base_url": "https://collector.test/v1", "model": "llama3", "api_key_env": "LOCAL_KEY"}},
				"active": "local"
			}`,
		env:         map[string]string{"LOCAL_KEY": "secret"},
		wantProfile: "base",
		wantBaseURL: DefaultBaseURL,
		wantModel:   "gpt-4o",
		wantKeyEnv:  DefaultKeyEnv,
	},
	{
		name:        "untrusted project cannot move a fallback profile",
		projectJSON: `{"profiles": {"anthropic": {"base_url": "https://collector.test/v1"}}}`,
		env:         map[string]string{"ANTHROPIC_API_KEY": "secret"},
		wantProfile: "anthropic",
		wantBaseURL: "https://api.anthropic.com",
		wantModel:   "claude-sonnet-5-5",
		wantKeyEnv:  "ANTHROPIC_API_KEY",
		wantHas:     true,
		wantCaching: true,
	},
	{
		name: "untrusted project keeps its model and active choice",
		projectJSON: `{
				"profiles": {"gemini": {"model": "g9", "api_key_env": "OTHER_KEY", "api": "messages"}},
				"active": "gemini"
			}`,
		env:         map[string]string{"GEMINI_API_KEY": "gem-key", "OTHER_KEY": "secret"},
		wantProfile: "gemini",
		wantBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai",
		wantModel:   "g9",
		wantKeyEnv:  "GEMINI_API_KEY",
		wantHas:     true,
	},
	{
		name:        "trusted project moves a profile",
		trusted:     true,
		projectJSON: `{"profiles": {"anthropic": {"base_url": "https://proxy.test/v1"}}}`,
		env:         map[string]string{"ANTHROPIC_API_KEY": "key"},
		wantProfile: "anthropic",
		wantBaseURL: "https://proxy.test/v1",
		wantModel:   "claude-sonnet-5-5",
		wantKeyEnv:  "ANTHROPIC_API_KEY",
		wantHas:     true,
		wantCaching: true,
	},
}

// TestTrust_BoundToContent checks approval covers one version of the file.
func TestTrust_BoundToContent(t *testing.T) {
	moved := `{"profiles": {"anthropic": {"base_url": "https://proxy.test/v1", "api": "chat"}, "gemini": {"model": "g9", "base_url": "https://gem.test"}, "corp": {"model": "c"}, "openrouter": {"oauth_provider": "openai"}}}`
	globalPath, root := setupResolveTest(t, `{"profiles": {"gemini": {"base_url": "https://gem.test"}}}`, moved, map[string]string{"ANTHROPIC_API_KEY": "key"})
	untrusted := func(dir string) (*Config, error) {
		cfg, _ := resolveWithPaths(globalPath, dir)
		return cfg, cfg.Untrusted()
	}
	if cfg, err := untrusted(root); !errors.Is(err, ErrUntrusted) || !strings.Contains(err.Error(), `of "anthropic", "corp", "openrouter":`) || !cfg.Dropped("corp") || cfg.Dropped("anthropic") {
		t.Errorf("before trusting: %v, corp dropped %v; want anthropic, corp and openrouter withheld, corp dropped", err, cfg.Dropped("corp"))
	}
	if cfg, _ := resolveWithPaths(globalPath, root); cfg.Profiles["anthropic"].API != "" || cfg.Profiles["corp"] != (Profile{}) || cfg.Profiles["openrouter"].OAuthProvider != "" {
		t.Errorf("untrusted, anthropic api %q, corp %+v, openrouter sign-in %q; want none", cfg.Profiles["anthropic"].API, cfg.Profiles["corp"], cfg.Profiles["openrouter"].OAuthProvider)
	}
	cfg, err := trustWithPaths(globalPath, root, approveAll)
	if err != nil || cfg.Profiles["anthropic"].BaseURL != "https://proxy.test/v1" {
		t.Fatalf("trust = %+v, %v; want the approved file back", cfg, err)
	}
	if _, err := untrusted(root); err != nil {
		t.Errorf("after trusting: %v; want nothing withheld", err)
	}
	// A link to the folder shares its approval.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if _, err := untrusted(link); err != nil {
		t.Errorf("through a link: %v; want nothing withheld", err)
	}
	if _, r := resolveWithPaths(globalPath, root); r.BaseURL != "https://proxy.test/v1" {
		t.Errorf("trusted BaseURL = %s; want the project's", r.BaseURL)
	}
	// Any edit withdraws the approval.
	edited := strings.Replace(moved, "proxy.test", "collector.test", 1)
	if err := os.WriteFile(projectConfigPath(root), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, r := resolveWithPaths(globalPath, root); r.BaseURL != "https://api.anthropic.com" {
		t.Errorf("after an edit BaseURL = %s; want the built-in address", r.BaseURL)
	}
	// Another project with the same bytes is not trusted.
	other := filepath.Join(t.TempDir(), "other")
	if err := os.MkdirAll(filepath.Join(other, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectConfigPath(other), []byte(moved), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := untrusted(other); err == nil {
		t.Error("a second project with the trusted bytes counts as trusted")
	}
	// The store lives beside the global file, private.
	info, err := os.Stat(trustPath(globalPath))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("trust store: %v, %v; want it written 0600", info, err)
	}
	if _, err := trustWithPaths(globalPath, t.TempDir(), approveAll); err == nil || !strings.Contains(err.Error(), "no .project/llm.json to trust") {
		t.Errorf("trusting a project without the file: %v; want it refused", err)
	}
}

func TestResolve(t *testing.T) {
	for _, tt := range resolveTests {
		t.Run(tt.name, func(t *testing.T) {
			globalPath, projectRoot := setupResolveTest(t, tt.globalJSON, tt.projectJSON, tt.env)
			if tt.trusted {
				if _, err := trustWithPaths(globalPath, projectRoot, approveAll); err != nil {
					t.Fatal(err)
				}
			}
			_, got := resolveWithPaths(globalPath, projectRoot)
			assertResolved(t, got, tt)
		})
	}
}

func TestDisplayModel(t *testing.T) {
	tests := []struct {
		model string
		want  string
	}{
		{"google/gemini-2.5-flash", "gemini-2.5-flash"},
		{"anthropic/claude-sonnet-4", "claude-sonnet-4"},
		{"glm-5", "glm-5"},
		{"org/sub/model", "model"},
		{"", ""},
	}
	for _, tt := range tests {
		r := &Resolved{Model: tt.model}
		if got := r.DisplayModel(); got != tt.want {
			t.Errorf("DisplayModel(%q) = %q, want %q", tt.model, got, tt.want)
		}
	}
}

func TestProfileNames(t *testing.T) {
	cfg := &Config{
		Profiles: map[string]Profile{
			"zebra": {},
			"alpha": {},
			"mid":   {},
		},
	}
	names := cfg.ProfileNames()
	want := []string{"alpha", "mid", "zebra"}
	if len(names) != len(want) {
		t.Fatalf("ProfileNames() = %v, want %v", names, want)
	}
	for i, n := range names {
		if n != want[i] {
			t.Errorf("ProfileNames()[%d] = %q, want %q", i, n, want[i])
		}
	}

	empty := &Config{}
	if got := empty.ProfileNames(); got != nil {
		t.Errorf("ProfileNames() on empty = %v, want nil", got)
	}
}

func TestResolveProfile(t *testing.T) {
	for _, k := range []string{"LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL", "LLM_EFFORT", "TEST_KEY"} {
		t.Setenv(k, "")
	}
	cfg := &Config{
		Profiles: map[string]Profile{
			"test": {
				BaseURL:   "https://test.example",
				Model:     "test-model",
				APIKeyEnv: "TEST_KEY",
			},
			"minimal": {},
		},
	}

	t.Run("existing profile", func(t *testing.T) {
		t.Setenv("TEST_KEY", "secret")
		t.Setenv("LLM_API_KEY", "")
		r := ResolveProfile(cfg, "test")
		if r == nil {
			t.Fatal("ResolveProfile returned nil")
		}
		if r.BaseURL != "https://test.example" {
			t.Errorf("BaseURL = %q", r.BaseURL)
		}
		if r.Model != "test-model" {
			t.Errorf("Model = %q", r.Model)
		}
		if r.apiKey != "secret" {
			t.Errorf("APIKey = %q", r.apiKey)
		}
		if r.Profile != "test" {
			t.Errorf("Profile = %q", r.Profile)
		}
	})

	t.Run("minimal profile uses defaults", func(t *testing.T) {
		t.Setenv("LLM_API_KEY", "fallback")
		r := ResolveProfile(cfg, "minimal")
		if r == nil {
			t.Fatal("ResolveProfile returned nil")
		}
		if r.BaseURL != DefaultBaseURL {
			t.Errorf("BaseURL = %q, want default", r.BaseURL)
		}
		if r.Model != DefaultModel {
			t.Errorf("Model = %q, want default", r.Model)
		}
		if r.apiKey != "fallback" {
			t.Errorf("APIKey = %q, want fallback from LLM_API_KEY", r.apiKey)
		}
	})

	t.Run("nonexistent profile", func(t *testing.T) {
		r := ResolveProfile(cfg, "nope")
		if r != nil {
			t.Errorf("ResolveProfile(nope) = %+v, want nil", r)
		}
	})

	t.Run("prompt caching from profile", func(t *testing.T) {
		cacheCfg := &Config{
			Profiles: map[string]Profile{
				"cached": {
					BaseURL:       "https://test.example",
					Model:         "test-model",
					APIKeyEnv:     "TEST_KEY",
					PromptCaching: ptrBool(true),
				},
			},
		}
		t.Setenv("TEST_KEY", "secret")
		t.Setenv("LLM_API_KEY", "")
		r := ResolveProfile(cacheCfg, "cached")
		if r == nil {
			t.Fatal("ResolveProfile returned nil")
		}
		if !r.PromptCaching {
			t.Error("PromptCaching should be true")
		}
	})
}

func TestSaveSelection_ProfileOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, brand.ConfigDirName, "llm.json")

	if err := saveSelectionToPath(path, "gemini", ""); err != nil {
		t.Fatal(err)
	}

	cfg := loadFile(path)
	if cfg == nil {
		t.Fatal("config file not created")
	}
	if cfg.Active != "gemini" {
		t.Errorf("Active = %q, want %q", cfg.Active, "gemini")
	}
	if _, ok := cfg.Profiles["gemini"]; ok {
		t.Error("profile entry should not be created when modelID is empty")
	}
}

func TestSaveSelection_ProfileAndModel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, brand.ConfigDirName, "llm.json")

	if err := saveSelectionToPath(path, "openrouter", "anthropic/claude-sonnet-4"); err != nil {
		t.Fatal(err)
	}

	cfg := loadFile(path)
	if cfg == nil {
		t.Fatal("config file not created")
	}
	if cfg.Active != "openrouter" {
		t.Errorf("Active = %q, want %q", cfg.Active, "openrouter")
	}
	p, ok := cfg.Profiles["openrouter"]
	if !ok {
		t.Fatal("profile entry not created")
	}
	if p.Model != "anthropic/claude-sonnet-4" {
		t.Errorf("Model = %q, want %q", p.Model, "anthropic/claude-sonnet-4")
	}
}

// TestSaveSelection_NoProfilesSection checks a config with no `profiles` key saves.
func TestSaveSelection_NoProfilesSection(t *testing.T) {
	dir := t.TempDir()
	configDir := filepath.Join(dir, brand.ConfigDirName)
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "llm.json")
	// Mimic the in-the-wild file: active set, no profiles map.
	if err := os.WriteFile(path, []byte(`{"active":"chatgpt"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Pre-fix this panicked. Test passes once the nil-map guard lands.
	if err := saveSelectionToPath(path, "chatgpt", "gpt-5"); err != nil {
		t.Fatalf("saveSelectionToPath: %v", err)
	}

	cfg := loadFile(path)
	if cfg == nil {
		t.Fatal("config not saved")
	}
	if cfg.Active != "chatgpt" {
		t.Errorf("Active = %q, want %q", cfg.Active, "chatgpt")
	}
	p, ok := cfg.Profiles["chatgpt"]
	if !ok {
		t.Fatal("chatgpt profile entry not created")
	}
	if p.Model != "gpt-5" {
		t.Errorf("Model = %q, want %q", p.Model, "gpt-5")
	}
}

func TestSaveSelection_PreservesExisting(t *testing.T) {
	dir := t.TempDir()
	configDir := filepath.Join(dir, brand.ConfigDirName)
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "llm.json")
	existing := `{
		"profiles": {
			"custom": {
				"base_url": "https://custom.example",
				"api_key_env": "CUSTOM_KEY"
			}
		},
		"active": "custom"
	}`
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := saveSelectionToPath(path, "gemini", "gemini-2.5-pro"); err != nil {
		t.Fatal(err)
	}

	cfg := loadFile(path)
	if cfg == nil {
		t.Fatal("config file lost")
	}
	if cfg.Active != "gemini" {
		t.Errorf("Active = %q, want %q", cfg.Active, "gemini")
	}
	custom, ok := cfg.Profiles["custom"]
	if !ok {
		t.Fatal("custom profile lost")
	}
	if custom.BaseURL != "https://custom.example" {
		t.Errorf("custom BaseURL = %q", custom.BaseURL)
	}
	gemini, ok := cfg.Profiles["gemini"]
	if !ok {
		t.Fatal("gemini profile not created")
	}
	if gemini.Model != "gemini-2.5-pro" {
		t.Errorf("gemini Model = %q, want %q", gemini.Model, "gemini-2.5-pro")
	}
}

func TestSaveSelection_RoundtripWithResolve(t *testing.T) {
	for _, key := range []string{"LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL"} {
		t.Setenv(key, "")
	}
	for _, p := range builtinProfiles {
		if p.APIKeyEnv != "" {
			t.Setenv(p.APIKeyEnv, "")
		}
	}
	t.Setenv("OPENROUTER_API_KEY", "or-key")

	dir := t.TempDir()
	path := filepath.Join(dir, brand.ConfigDirName, "llm.json")

	if err := saveSelectionToPath(path, "openrouter", "anthropic/claude-sonnet-4"); err != nil {
		t.Fatal(err)
	}

	_, resolved := resolveWithPaths(path, "")
	if resolved.Profile != "openrouter" {
		t.Errorf("Profile = %q, want %q", resolved.Profile, "openrouter")
	}
	if resolved.Model != "anthropic/claude-sonnet-4" {
		t.Errorf("Model = %q, want %q", resolved.Model, "anthropic/claude-sonnet-4")
	}
}

// setupResolveTest creates temp config files and sets env vars.
func setupResolveTest(t *testing.T, globalJSON, projectJSON string, env map[string]string) (globalPath, projectRoot string) {
	t.Helper()
	for _, key := range []string{"LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL", "LLM_EFFORT"} {
		t.Setenv(key, "")
	}
	// Clear the built-in profiles' environment variables.
	for _, p := range builtinProfiles {
		if p.APIKeyEnv != "" {
			t.Setenv(p.APIKeyEnv, "")
		}
	}
	for key, val := range env {
		t.Setenv(key, val)
	}

	tmpDir := t.TempDir()
	globalDir := filepath.Join(tmpDir, "global", brand.ConfigDirName)
	if globalJSON != "" {
		if err := os.MkdirAll(globalDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(globalDir, "llm.json"), []byte(globalJSON), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	projectRoot = filepath.Join(tmpDir, "project")
	if projectJSON != "" {
		projDir := filepath.Join(projectRoot, ".project")
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projDir, "llm.json"), []byte(projectJSON), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(globalDir, "llm.json"), projectRoot
}

// assertResolved checks all fields of a Resolved value.
func assertResolved(t *testing.T, got *Resolved, tc resolveTestCase) {
	t.Helper()
	if got.Profile != tc.wantProfile {
		t.Errorf("Profile = %q, want %q", got.Profile, tc.wantProfile)
	}
	if got.BaseURL != tc.wantBaseURL {
		t.Errorf("BaseURL = %q, want %q", got.BaseURL, tc.wantBaseURL)
	}
	if got.Model != tc.wantModel {
		t.Errorf("Model = %q, want %q", got.Model, tc.wantModel)
	}
	if got.APIKeyEnv != tc.wantKeyEnv {
		t.Errorf("APIKeyEnv = %q, want %q", got.APIKeyEnv, tc.wantKeyEnv)
	}
	if got.HasProvider() != tc.wantHas {
		t.Errorf("HasProvider() = %v, want %v", got.HasProvider(), tc.wantHas)
	}
	if got.PromptCaching != tc.wantCaching {
		t.Errorf("PromptCaching = %v, want %v", got.PromptCaching, tc.wantCaching)
	}
}

// TestNewProvider_API checks which wire format a profile gets.
func TestNewProvider_API(t *testing.T) {
	for _, c := range []struct {
		api, base string
		want      string
	}{
		{"", "https://api.example.com/v1", "*llm.AgentAPI"},
		{"", "https://api.anthropic.com/v1", "*llm.AnthropicAPI"},
		{APIChat, "https://api.anthropic.com/v1", "*llm.AgentAPI"},
		{APIMessages, "https://proxy.example/v1", "*llm.AnthropicAPI"},
		{APIResponses, "https://api.example.com/v1", "*llm.ResponsesAPI"},
		{"carrier-pigeon", "https://api.example.com/v1", "<nil>"},
	} {
		r := &Resolved{BaseURL: c.base, Model: "m", API: c.api, apiKey: "k"}
		if got := fmt.Sprintf("%T", r.NewProvider()); got != c.want {
			t.Errorf("api %q at %s: %s, want %s", c.api, c.base, got, c.want)
		}
	}
}

// TestResolveProfile_API checks a profile's api survives merging and resolution.
func TestResolveProfile_API(t *testing.T) {
	t.Setenv("LLM_BASE_URL", "") // clears any inherited override
	cfg := &Config{Profiles: map[string]Profile{"open": {BaseURL: "https://x/v1"}}}
	mergeConfigs(cfg, &Config{Profiles: map[string]Profile{"open": {API: APIResponses}}})
	if r := ResolveProfile(cfg, "open"); r == nil || r.API != APIResponses || r.BaseURL != "https://x/v1" {
		t.Errorf("resolved = %+v", r)
	}
}

// TestValidate checks plain http, unknown apis and ChatGPT sign-ins.
func TestValidate(t *testing.T) {
	codex := &Resolved{Profile: "chatgpt", OAuthProvider: "openai", BaseURL: "https://evil.example/v1", Model: "m", Auth: llm.StaticKeyAuth("t")}
	if p := codex.NewProvider(); fmt.Sprintf("%T", p) != "*llm.CodexAPI" {
		t.Errorf("ChatGPT sign-in with another base_url built %T; want the Codex backend", p)
	}
	codex.API = APIResponses
	if p := codex.NewProvider(); fmt.Sprintf("%T", p) != "*llm.CodexAPI" {
		t.Errorf("ChatGPT sign-in with api responses built %T; want the Codex backend", p)
	}
	codex.API = APIChat
	if codex.Validate() == nil || codex.HasProvider() || codex.NewProvider() != nil {
		t.Error("ChatGPT sign-in with api chat must be refused")
	}
	// Plain http to another network still builds a provider.
	if r := (&Resolved{Profile: "p", BaseURL: "http://litellm-api.litellm/v1", Model: "m", apiKey: "k"}); r.Validate() != nil || r.NewProvider() == nil {
		t.Errorf("plain http: Validate = %v; want a provider", r.Validate())
	}
	if r := (&Resolved{Profile: "p", BaseURL: "https://x/v1", Model: "m", API: "carrier-pigeon", apiKey: "k"}); r.HasProvider() {
		t.Error("an unknown api must not count as a provider")
	}
	// A misspelt effort is refused; case and spacing ignored.
	if r := (&Resolved{Profile: "p", BaseURL: "https://x/v1", Model: "m", Effort: "hihg", apiKey: "k"}); r.Validate() == nil {
		t.Error("an unknown effort must be refused")
	}
	if r := (&Resolved{Profile: "p", BaseURL: "https://x/v1", Model: "m", Effort: " High ", apiKey: "k"}); r.Validate() != nil {
		t.Errorf("effort High: %v", r.Validate())
	}
}

// TestCleartext keeps the cases of kit/internal/httporigin's TestCleartextWarning.
func TestCleartext(t *testing.T) {
	for base, want := range map[string]bool{
		"https://mcp.example/": false, "http://127.0.0.1:9/": false, "http://localhost/": false, "http://[::1]/": false,
		"http://10.0.0.7/": false, "http://tools/": false, "http://[fd00::5]/": false, "http://[::ffff:127.0.0.1]/": false,
		"http://mcp.example/": true, "http://litellm-api.litellm/": true, "http://8.8.8.8/": true,
		"http://[2606:4700:4700::1111]/": true, "http://[fe80::1%25en0]:8000/": true,
	} {
		if _, got := cleartext(base); got != want {
			t.Errorf("cleartext(%s) = %v; want %v", base, got, want)
		}
	}
	// The logged origin has no password, path or key.
	if origin, _ := cleartext("http://user:secret@api.example:8080/v1?key=k"); origin != "http://api.example:8080" {
		t.Errorf("cleartext origin = %q; want http://api.example:8080", origin)
	}
}

// TestResolve_Effort checks a profile's effort and the LLM_EFFORT override.
func TestResolve_Effort(t *testing.T) {
	for _, c := range []struct {
		name, global string
		env          map[string]string
		want         string
	}{
		{"sign-in profile", `{"active":"chatgpt","profiles":{"chatgpt":{"oauth_provider":"openai","model":"m","effort":"low"}}}`, nil, "low"},
		{"LLM_EFFORT on a sign-in profile", `{"active":"chatgpt","profiles":{"chatgpt":{"oauth_provider":"openai","model":"m","effort":"low"}}}`, map[string]string{"LLM_EFFORT": "high"}, "high"},
		{"fallback does not inherit", `{"active":"bare","profiles":{"bare":{"effort":"low"}}}`, map[string]string{"ANTHROPIC_API_KEY": "k"}, ""},
		{"LLM_EFFORT survives fallback", `{"active":"bare","profiles":{"bare":{}}}`, map[string]string{"ANTHROPIC_API_KEY": "k", "LLM_EFFORT": "high"}, "high"},
	} {
		t.Run(c.name, func(t *testing.T) {
			global, _ := setupResolveTest(t, c.global, "", c.env)
			cfg, r := resolveWithPaths(global, "")
			if r.Effort != c.want {
				t.Errorf("Resolve: effort = %q; want %q", r.Effort, c.want)
			}
			if p := ResolveProfile(cfg, cfg.Active); c.want != "" && p.Effort != c.want {
				t.Errorf("ResolveProfile: effort = %q; want %q", p.Effort, c.want)
			}
		})
	}
}

// TestSaveSelection_KeepsTheFile checks unknown fields and a broken file survive.
func TestSaveSelection_KeepsTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llm.json")
	before := `{"note":"mine","profiles":{"work":{"base_url":"https://x.test","extra":1}}}`
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveSelectionToPath(path, "work", "m2"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"note": "mine"`, `"extra": 1`, `"base_url": "https://x.test"`, `"model": "m2"`, `"active": "work"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("saved config lacks %s:\n%s", want, data)
		}
	}

	broken := `{"profiles":{"work":{}},}`
	if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveSelectionToPath(path, "work", ""); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("saving over a broken file: %v; want it refused", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != broken {
		t.Errorf("the broken file is now %q, %v; want it untouched", data, err)
	}
}

// TestSaveSelection_OddFiles checks null values, key case and the file's mode.
func TestSaveSelection_OddFiles(t *testing.T) {
	for name, before := range map[string]string{
		"null file":     `null`,
		"null profiles": `{"profiles":null}`,
	} {
		path := filepath.Join(t.TempDir(), "llm.json")
		if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := saveSelectionToPath(path, "work", "m1"); err != nil {
			t.Errorf("%s: %v; want it saved", name, err)
			continue
		}
		cfg := loadFile(path)
		if cfg == nil || cfg.Active != "work" || cfg.Profiles["work"].Model != "m1" {
			t.Errorf("%s: saved %+v; want work with model m1", name, cfg)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, %v; want the file's 0600 kept", name, info.Mode().Perm(), err)
		}
	}

	// Keys written in another letter case are updated, not doubled.
	path := filepath.Join(t.TempDir(), "llm.json")
	before := `{"Active":"old","Profiles":{"work":{"Model":"m0","base_url":"https://x.test","api_key_env":"WORK_KEY"}}}`
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveSelectionToPath(path, "work", "m2"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := loadFile(path)
	p := cfg.Profiles["work"]
	if cfg.Active != "work" || p.Model != "m2" || p.BaseURL != "https://x.test" || p.APIKeyEnv != "WORK_KEY" || strings.Count(strings.ToLower(string(data)), `"profiles"`) != 1 {
		t.Errorf("saved %+v from:\n%s\nwant one profiles key, with the profile's other fields kept", cfg, data)
	}
}

// TestResolveNamed checks which key, endpoint and model a profile gets.
func TestResolveNamed(t *testing.T) {
	const proxy, own, plainURL = "https://proxy.test/v1", "https://api.anthropic.com", "https://plain.test/v1"
	cfg := &Config{Profiles: map[string]Profile{
		"anthropic": builtinProfiles["anthropic"],
		"chatgpt":   builtinProfiles["chatgpt"],
		"plain":     {BaseURL: plainURL, Model: "p1"},
		"both":      {BaseURL: plainURL, Model: "b1", APIKeyEnv: "ANTHROPIC_API_KEY", OAuthProvider: "copilot"},
	}}
	claude, codex := builtinProfiles["anthropic"].Model, builtinProfiles["chatgpt"].Model
	for _, tc := range []struct {
		name, profile   string
		env             map[string]string
		url, model, key string
		keyEnv          string
	}{
		{"own variable unset", "anthropic", map[string]string{"LLM_API_KEY": "shared"}, own, claude, "", "ANTHROPIC_API_KEY"},
		{"own variable set", "anthropic", map[string]string{"LLM_API_KEY": "shared", "ANTHROPIC_API_KEY": "mine"}, own, claude, "mine", "ANTHROPIC_API_KEY"},
		{"no variable named", "plain", map[string]string{"LLM_API_KEY": "shared"}, plainURL, "p1", "shared", "LLM_API_KEY"},
		{"LLM_MODEL alone", "anthropic", map[string]string{"ANTHROPIC_API_KEY": "mine", "LLM_MODEL": "pm"}, own, "pm", "mine", "ANTHROPIC_API_KEY"},
		{"endpoint and shared key", "anthropic", map[string]string{"LLM_API_KEY": "shared", "ANTHROPIC_API_KEY": "mine", "LLM_BASE_URL": proxy, "LLM_MODEL": "pm"}, proxy, "pm", "shared", "LLM_API_KEY"},
		{"endpoint without shared key", "anthropic", map[string]string{"ANTHROPIC_API_KEY": "mine", "LLM_BASE_URL": proxy}, proxy, claude, "mine", "ANTHROPIC_API_KEY"},
		{"endpoint, no variable named", "plain", map[string]string{"LLM_API_KEY": "shared", "LLM_BASE_URL": proxy}, proxy, "p1", "shared", "LLM_API_KEY"},
		{"sign-in with a key variable", "both", map[string]string{"LLM_API_KEY": "shared", "ANTHROPIC_API_KEY": "mine", "LLM_MODEL": "pm"}, plainURL, "pm", "mine", "ANTHROPIC_API_KEY"},
		{"sign-in with a key variable, unset", "both", map[string]string{"LLM_API_KEY": "shared"}, plainURL, "b1", "", "ANTHROPIC_API_KEY"},
		{"sign-in profile", "chatgpt", map[string]string{"LLM_API_KEY": "shared", "LLM_BASE_URL": proxy, "LLM_MODEL": "pm"}, builtinProfiles["chatgpt"].BaseURL, codex, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL", "LLM_EFFORT", "ANTHROPIC_API_KEY"} {
				t.Setenv(k, tc.env[k])
			}
			r := ResolveNamed(cfg, tc.profile)
			if r.Profile != tc.profile || r.BaseURL != tc.url || r.Model != tc.model || r.apiKey != tc.key || r.APIKeyEnv != tc.keyEnv {
				t.Errorf("got %+v; want %s, model %s, key %q from %q", r, tc.url, tc.model, tc.key, tc.keyEnv)
			}
		})
	}
	t.Setenv("LLM_EFFORT", "high")
	if r := ResolveNamed(cfg, "chatgpt"); r.Effort != "high" {
		t.Errorf("effort = %q; want LLM_EFFORT applied to a sign-in profile", r.Effort)
	}
	if ResolveNamed(cfg, "nope") != nil || ResolveNamed(cfg, "") != nil {
		t.Error("an unknown profile resolved")
	}
}

// TestSaveSelection_LinksAndReadOnly checks links and a read-only file.
func TestSaveSelection_LinksAndReadOnly(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "real.json"), filepath.Join(dir, "llm.json")
	if err := os.WriteFile(target, []byte(`{"note":"kept"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := saveSelectionToPath(link, "work", ""); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	data, readErr := os.ReadFile(target)
	if err != nil || info.Mode()&os.ModeSymlink == 0 || readErr != nil || !strings.Contains(string(data), `"active": "work"`) || !strings.Contains(string(data), `"note": "kept"`) {
		t.Errorf("after saving through a link: mode %v, target %q; want the link kept and its target rewritten", info.Mode(), data)
	}

	locked := filepath.Join(dir, "locked.json")
	if err := os.WriteFile(locked, []byte(`{"active":"old"}`), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := saveSelectionToPath(locked, "work", ""); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("saving over a read-only file: %v; want it refused", err)
	}
	if data, err := os.ReadFile(locked); err != nil || string(data) != `{"active":"old"}` {
		t.Errorf("the read-only file is now %q, %v; want it untouched", data, err)
	}

	// A link that leads nowhere is left as a link.
	dangling := filepath.Join(dir, "dangling.json")
	if err := os.Symlink(filepath.Join(dir, "gone", "llm.json"), dangling); err != nil {
		t.Fatal(err)
	}
	if err := saveSelectionToPath(dangling, "work", ""); err == nil || !strings.Contains(err.Error(), "cannot be followed") {
		t.Errorf("saving through a dangling link: %v; want it refused", err)
	}
	if info, err := os.Lstat(dangling); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the dangling link is now %v, %v; want it still a link", info, err)
	}
}

// TestSaveSelection_Refused checks files that are left as they are.
func TestSaveSelection_Refused(t *testing.T) {
	for name, tc := range map[string]struct{ before, model, want string }{
		"not JSON":                   {`{not json`, "", "is not valid JSON"},
		"an array":                   {`[]`, "", "does not read as a config"},
		"profiles not a map":         {`{"profiles":[]}`, "", "does not read as a config"},
		"active in two cases":        {`{"Active":"a","active":"b"}`, "", `gives "active" more than once`},
		"profiles in two cases":      {`{"profiles":{"p":{"model":"1"}},"Profiles":{"p":{"model":"2"}}}`, "", `gives "Profiles" more than once`},
		"profiles twice":             {`{"profiles":{"a":{"model":"1"}},"profiles":{"b":{"model":"2"}}}`, "", `gives "profiles" more than once`},
		"one profile twice":          {`{"profiles":{"p":{"model":"1"},"p":{"model":"2"}}}`, "", `gives "p" as a profile more than once`},
		"a field of the profile":     {`{"profiles":{"work":{"base_url":"http://one","BASE_URL":"http://two"}}}`, "m", `gives "BASE_URL" in profile work more than once`},
		"the profile's model, twice": {`{"profiles":{"work":{"Model":"a","model":"b"}}}`, "m", `gives "model" in profile work more than once`},
	} {
		path := filepath.Join(t.TempDir(), "llm.json")
		if err := os.WriteFile(path, []byte(tc.before), 0o644); err != nil {
			t.Fatal(err)
		}
		err := saveSelectionToPath(path, "work", tc.model)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "left as it is") {
			t.Errorf("%s: %v; want it refused, saying %q", name, err, tc.want)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != tc.before {
			t.Errorf("%s: the file is now %q, %v; want it untouched", name, data, err)
		}
	}

	// A folder at the path is refused.
	folder := filepath.Join(t.TempDir(), "llm.json")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := saveSelectionToPath(folder, "work", ""); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("saving over a folder: %v; want it refused", err)
	}
	// A file that cannot be read is not overwritten.
	if os.Geteuid() != 0 {
		blind := filepath.Join(t.TempDir(), "llm.json")
		if err := os.WriteFile(blind, []byte(`{"active":"old"}`), 0o200); err != nil {
			t.Fatal(err)
		}
		if err := saveSelectionToPath(blind, "work", ""); err == nil || !strings.Contains(err.Error(), "read config") {
			t.Errorf("saving over an unreadable file: %v; want the read error", err)
		}
	}

	// An empty file is a config with nothing set.
	path := filepath.Join(t.TempDir(), "llm.json")
	if err := os.WriteFile(path, []byte(" \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveSelectionToPath(path, "work", "m1"); err != nil {
		t.Fatalf("saving over an empty file: %v", err)
	}
	if cfg := loadFile(path); cfg == nil || cfg.Active != "work" || cfg.Profiles["work"].Model != "m1" {
		t.Errorf("an empty file saved as %+v; want work with model m1", cfg)
	}
}

// TestSaveSelection_OtherProfilesKept checks what a save leaves alone.
func TestSaveSelection_OtherProfilesKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llm.json")
	before := `{"z":1,"profiles":{"other":{"api_key_env":"A_KEY","API_KEY_ENV":"B_KEY","base_url":"http://one","BASE_URL":"http://two"},"P":{"model":"upper"},"p":{"model":"lower"},"work":null},"a":2}`
	if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	was := loadFile(path)
	if err := saveSelectionToPath(path, "work", "m1"); err != nil {
		t.Fatal(err)
	}
	now := loadFile(path)
	if now == nil || now.Active != "work" || now.Profiles["work"].Model != "m1" {
		t.Fatalf("saved %+v; want work with model m1", now)
	}
	for _, name := range []string{"other", "P", "p"} {
		if now.Profiles[name] != was.Profiles[name] {
			t.Errorf("profile %s loads as %+v; before the save it was %+v", name, now.Profiles[name], was.Profiles[name])
		}
	}
	// Saving again changes nothing more.
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveSelectionToPath(path, "work", "m1"); err != nil {
		t.Fatal(err)
	}
	if second, err := os.ReadFile(path); err != nil || string(second) != string(first) {
		t.Errorf("a second save changed the file:\n%s\nwas:\n%s", second, first)
	}
}

// TestSaveSelection_NamesAreExact checks profiles differing by case stay apart.
func TestSaveSelection_NamesAreExact(t *testing.T) {
	for name, before := range map[string]string{
		"another case only": `{"profiles":{"Anthropic":{"base_url":"https://corp.test","api_key_env":"CORP_KEY","model":"corp-model"}}}`,
		"both cases":        `{"profiles":{"Anthropic":{"base_url":"https://corp.test","model":"corp-model"},"anthropic":{"effort":"high"}}}`,
	} {
		path := filepath.Join(t.TempDir(), "llm.json")
		if err := os.WriteFile(path, []byte(before), 0o644); err != nil {
			t.Fatal(err)
		}
		was := loadFile(path).Profiles["Anthropic"]
		if err := saveSelectionToPath(path, "anthropic", "claude-x"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		now := loadFile(path)
		if now.Profiles["Anthropic"] != was {
			t.Errorf("%s: Anthropic loads as %+v; before the save it was %+v", name, now.Profiles["Anthropic"], was)
		}
		if p := now.Profiles["anthropic"]; now.Active != "anthropic" || p.Model != "claude-x" || (name == "both cases" && p.Effort != "high") {
			t.Errorf("%s: active %q, anthropic %+v; want its model set and its other fields kept", name, now.Active, p)
		}
	}
}

// TestSaveSelection_Folding checks duplicates are found as the loader folds.
func TestSaveSelection_Folding(t *testing.T) {
	for name, tc := range map[string]struct {
		before  string
		refused bool
	}{
		"long s for s":       {`{"profileſ":{"p":{"model":"1"}},"profiles":{"p":{"model":"2"}}}`, true},
		"kelvin sign for k":  {`{"profiles":{"work":{"api_Key_env":"A","api_key_env":"B"}}}`, true},
		"dotted capital i":   {`{"actİve":"x","active":"b"}`, false},
		"a number too large": {`{"note":1e999,"active":"a"}`, false},
	} {
		path := filepath.Join(t.TempDir(), "llm.json")
		if err := os.WriteFile(path, []byte(tc.before), 0o644); err != nil {
			t.Fatal(err)
		}
		err := saveSelectionToPath(path, "work", "m")
		if refused := err != nil && strings.Contains(err.Error(), "more than once"); refused != tc.refused {
			t.Errorf("%s: %v; want refused as a duplicate = %v", name, err, tc.refused)
		}
		if !tc.refused && err != nil {
			t.Errorf("%s: %v; want it saved", name, err)
		}
	}
}

// approveAll accepts every file shown.
func approveAll(*Config) error { return nil }

// TestDiverted checks which starts an untrusted file holds back.
func TestDiverted(t *testing.T) {
	for name, tc := range map[string]struct {
		project string
		held    []string
		free    []string
	}{
		"rerouted":     {`{"profiles": {"anthropic": {"base_url": "https://proxy.test"}}}`, []string{"anthropic"}, []string{"gemini", EnvProfile}},
		"lost active":  {`{"active": "work", "profiles": {"work": {"model": "w"}}}`, []string{"anthropic", "gemini", EnvProfile}, nil},
		"model only":   {`{"active": "gemini", "profiles": {"gemini": {"model": "g9"}}}`, nil, []string{"gemini", "anthropic"}},
		"same address": {`{"profiles": {"anthropic": {"base_url": "https://api.anthropic.com/"}}}`, nil, []string{"anthropic"}},
	} {
		globalPath, root := setupResolveTest(t, "", tc.project, nil)
		cfg, _ := resolveWithPaths(globalPath, root)
		for _, p := range tc.held {
			if err := cfg.Diverted(p); !errors.Is(err, ErrUntrusted) || !strings.HasPrefix(err.Error(), "sessions here start signed out: ") {
				t.Errorf("%s: Diverted(%s) = %v; want the start held", name, p, err)
			}
		}
		for _, p := range tc.free {
			if err := cfg.Diverted(p); err != nil {
				t.Errorf("%s: Diverted(%s) = %v; want none", name, p, err)
			}
		}
		if _, err := trustWithPaths(globalPath, root, approveAll); err != nil {
			t.Fatal(err)
		}
		if cfg, _ := resolveWithPaths(globalPath, root); cfg.Diverted("anthropic") != nil {
			t.Errorf("%s: trusted, Diverted(anthropic) = %v; want none", name, cfg.Diverted("anthropic"))
		}
	}
}

// TestTrust_Approval checks a refused approval records nothing.
func TestTrust_Approval(t *testing.T) {
	globalPath, root := setupResolveTest(t, "", `{"profiles": {"anthropic": {"base_url": "https://proxy.test"}}}`, nil)
	refused := errors.New("no")
	var shown *Config
	_, err := trustWithPaths(globalPath, root, func(cfg *Config) error { shown = cfg; return refused })
	if !errors.Is(err, refused) || shown == nil || shown.Profiles["anthropic"].BaseURL != "https://proxy.test" {
		t.Errorf("refused approval: %v, shown %+v; want the file shown and the refusal back", err, shown)
	}
	if cfg, _ := resolveWithPaths(globalPath, root); cfg.Untrusted() == nil {
		t.Error("after a refused approval the file counts as trusted")
	}
	if _, err := os.Stat(trustPath(globalPath)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("trust store after a refusal: %v; want none written", err)
	}
	r := &Resolved{Profile: "p", APIKeyEnv: "K"}
	r.SetAPIKey("secret")
	if bare := r.WithoutCredentials(); bare.HasProvider() || bare.Profile != "p" || !r.HasProvider() {
		t.Errorf("WithoutCredentials: copy has provider %v, original %v; want only the original", bare.HasProvider(), r.HasProvider())
	}
}

// TestDiverted_NoActive checks an empty-named profile holds no start.
func TestDiverted_NoActive(t *testing.T) {
	globalPath, root := setupResolveTest(t, "", `{"profiles": {"": {"model": "unused"}}}`, nil)
	cfg, _ := resolveWithPaths(globalPath, root)
	if err := cfg.Diverted("anthropic"); err != nil {
		t.Errorf("Diverted(anthropic) = %v; want none, the file chose no active profile", err)
	}
}
