// Package llmconfig loads and merges LLM provider configuration.
package llmconfig

import (
	"cmp"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/oauth"
)

// Profile holds the configuration for a single LLM provider endpoint.
type Profile struct {
	// BaseURL is the provider's API base URL (e.g., "https://api.minimax.io/v1").
	BaseURL string `json:"base_url,omitempty"`
	// Model is the model identifier (e.g., "gemini-3.8-flash").
	Model string `json:"model,omitempty"`
	// APIKeyEnv names the environment variable holding the API key.
	APIKeyEnv string `json:"api_key_env,omitempty"`
	// PromptCaching enables cache_control annotations on messages and tools.
	PromptCaching *bool `json:"prompt_caching,omitempty"`
	// OAuthProvider identifies the OAuth provider for subscription-based auth.
	OAuthProvider string `json:"oauth_provider,omitempty"`
	// API is the wire format the endpoint speaks.
	API string `json:"api,omitempty"`
	// Effort is the reasoning effort (low|medium|high|xhigh|max).
	Effort string `json:"effort,omitempty"`
}

// Wire formats a [Profile] can name in API.
const (
	// APIChat is OpenAI-compatible chat completions (/chat/completions).
	APIChat = "chat"
	// APIMessages is the Anthropic Messages API (/v1/messages).
	APIMessages = "messages"
	// APIResponses is Open Responses (/responses), the Responses API format.
	APIResponses = "responses"
)

// Config is an LLM configuration file's on-disk shape.
type Config struct {
	// Profiles maps profile names to their endpoint configurations.
	Profiles map[string]Profile `json:"profiles,omitempty"`
	// Active is the name of the currently selected profile.
	Active string `json:"active,omitempty"`

	// withheld names profiles an untrusted project file rerouted.
	withheld []string
	// dropped names profiles only an untrusted project file defines.
	dropped []string
	// lostActive marks an untrusted active choice of a dropped profile.
	lostActive bool
}

// Route is where, and with which credentials, a profile connects.
type Route struct {
	// BaseURL is the address, trailing slashes trimmed, default filled.
	BaseURL string
	// APIKeyEnv names the key's variable.
	APIKeyEnv string
	// OAuthProvider names the sign-in.
	OAuthProvider string
	// API is the wire format.
	API string
}

// Route returns p's route.
func (p Profile) Route() Route {
	return Route{
		BaseURL:       strings.TrimRight(cmp.Or(p.BaseURL, DefaultBaseURL), "/"),
		APIKeyEnv:     p.APIKeyEnv,
		OAuthProvider: p.OAuthProvider,
		API:           p.API,
	}
}

// Resolved holds the final merged configuration, all values populated.
type Resolved struct {
	// BaseURL is the full provider endpoint URL.
	BaseURL string
	// Model is the model identifier sent to the provider.
	Model string
	// apiKey is the actual secret resolved from the environment (private).
	apiKey string
	// APIKeyEnv is the environment variable name that supplied the key.
	APIKeyEnv string
	// Profile is the active profile name ("env" if env-var-only).
	Profile string
	// PromptCaching reports whether requests get cache_control annotations.
	PromptCaching bool
	// OAuthProvider identifies the OAuth provider for subscription-based auth.
	OAuthProvider string
	// Auth is an optional pre-configured authenticator.
	Auth llm.Auth
	// API is the profile's wire format.
	API string
	// Effort is the reasoning effort providers apply (low|medium|high|xhigh|max).
	Effort string
}

// DisplayModel returns a short display name for the model.
func (r *Resolved) DisplayModel() string {
	if i := strings.LastIndex(r.Model, "/"); i >= 0 {
		return r.Model[i+1:]
	}
	return r.Model
}

// HasProvider reports whether the configuration can build a provider.
func (r *Resolved) HasProvider() bool {
	if r.apiKey == "" && (r.OAuthProvider == "" || r.Auth == nil) {
		return false
	}
	return r.Validate() == nil
}

// Validate reports what stops the profile building a provider.
func (r *Resolved) Validate() error {
	if _, ok := r.wireAPI(); !ok {
		return fmt.Errorf("profile %s: unknown api %q (use %s, %s or %s)", r.Profile, r.API, APIChat, APIMessages, APIResponses)
	}
	if !r.effort().IsValid() {
		return fmt.Errorf("profile %s: unknown effort %q (use low, medium, high, xhigh or max)", r.Profile, r.Effort)
	}
	// A ChatGPT token works with the Codex backend alone.
	if r.chatGPT() && r.API != "" && r.API != APIResponses {
		return fmt.Errorf("profile %s: a ChatGPT sign-in works only with the Codex backend, not api %q", r.Profile, r.API)
	}
	return nil
}

// effort is the reasoning effort, lower-cased and trimmed.
func (r *Resolved) effort() llm.Effort {
	return llm.Effort(strings.ToLower(strings.TrimSpace(r.Effort)))
}

// chatGPT reports whether the profile signs in with ChatGPT.
func (r *Resolved) chatGPT() bool {
	return r.apiKey == "" && r.OAuthProvider == string(oauth.ProviderOpenAI)
}

// cleartext returns base's origin for plain-http, non-local hosts.
func cleartext(base string) (origin string, ok bool) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" {
		return "", false // https, or a URL the request itself will reject
	}
	host := u.Hostname()
	// An address is tried first; netip takes a zone.
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.IsLoopback() || ip.IsPrivate() {
			return "", false
		}
	} else if host == "localhost" || !strings.Contains(host, ".") {
		return "", false
	}
	return "http://" + u.Host, true
}

// warnedCleartext holds the origins already warned about.
var warnedCleartext sync.Map

// warnCleartext logs, once per origin, credentials sent over http.
func warnCleartext(profile, base string) {
	origin, ok := cleartext(base)
	if !ok {
		return
	}
	if _, seen := warnedCleartext.LoadOrStore(origin, true); !seen {
		slog.Warn("llmconfig: credentials go over plain http; use https unless the network secures it", "profile", profile, "origin", origin)
	}
}

// SetAPIKey sets the API key on the resolved configuration.
func (r *Resolved) SetAPIKey(key string) {
	if r.OAuthProvider == "" {
		r.apiKey = key
	}
}

// WithoutCredentials copies r without key or sign-in.
func (r *Resolved) WithoutCredentials() *Resolved {
	c := *r
	c.apiKey, c.Auth = "", nil
	return &c
}

// NewProvider creates an LLM provider from the resolved configuration.
func (r *Resolved) NewProvider() llm.Provider {
	// The API key takes priority over OAuth.
	if err := r.Validate(); err != nil {
		slog.Warn("llmconfig: no provider built", "err", err)
		return nil
	}
	effort := r.effort()
	api, _ := r.wireAPI() // Validate accepted it
	var auth llm.Auth
	switch {
	case r.apiKey != "" && api == APIMessages:
		auth = llm.AnthropicKeyAuth(r.apiKey)
	case r.apiKey != "":
		auth = llm.StaticKeyAuth(r.apiKey)
	case r.Auth == nil:
		return nil
	case r.chatGPT():
		return llm.NewCodexAPI(r.Model, r.Auth, effort)
	case r.OAuthProvider != "":
		auth = r.Auth
	default:
		return nil
	}
	warnCleartext(r.Profile, r.BaseURL) // credentials are set from here on
	switch api {
	case APIMessages:
		return llm.NewAnthropicAPI(r.BaseURL, r.Model, auth, r.PromptCaching, effort)
	case APIResponses:
		return llm.NewResponsesAPI(r.BaseURL, r.Model, auth, effort)
	}
	return llm.NewAgentAPI(r.BaseURL, r.Model, auth, r.PromptCaching, effort)
}

// wireAPI returns the profile's wire format or picks one.
func (r *Resolved) wireAPI() (api string, ok bool) {
	switch r.API {
	case APIChat, APIMessages, APIResponses:
		return r.API, true
	case "":
		if r.isAnthropicEndpoint() {
			return APIMessages, true
		}
		return APIChat, true
	}
	return "", false
}

// isAnthropicEndpoint reports whether the base URL is Anthropic's API.
func (r *Resolved) isAnthropicEndpoint() bool {
	return strings.Contains(r.BaseURL, "anthropic.com")
}

// ProfileNames returns the config's profile names, sorted.
func (c *Config) ProfileNames() []string {
	if len(c.Profiles) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(c.Profiles))
}
