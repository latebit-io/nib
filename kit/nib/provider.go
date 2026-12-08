package nib

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/ai/oauth"
)

// ResolveProvider resolves dir's model profile and attaches its credentials.
func ResolveProvider(dir string) (*llmconfig.Resolved, error) {
	cfg, resolved := llmconfig.Resolve(dir)
	return gated(cfg, start(cfg, resolved))
}

// StartProfile resolves dir's named profile as a session start.
func StartProfile(dir, name string) (*llmconfig.Resolved, error) {
	cfg, _ := llmconfig.Resolve(dir)
	r := llmconfig.ResolveNamed(cfg, name)
	if r == nil {
		return nil, unknownProfile(cfg, name)
	}
	return gated(cfg, r)
}

// gated attaches r's credentials unless cfg holds its start.
func gated(cfg *llmconfig.Config, r *llmconfig.Resolved) (*llmconfig.Resolved, error) {
	if err := cfg.Diverted(r.Profile); err != nil {
		return r.WithoutCredentials(), err
	}
	return r, attach(cfg, r)
}

// start is what sessions start with, credentials not yet attached.
func start(cfg *llmconfig.Config, resolved *llmconfig.Resolved) *llmconfig.Resolved {
	// A chosen profile is never replaced by another.
	if chosen := llmconfig.ResolveNamed(cfg, cfg.Active); chosen != nil && cfg.Active != "" {
		return chosen
	}
	return resolved
}

// attach gives resolved its saved sign-in or saved key.
func attach(cfg *llmconfig.Config, resolved *llmconfig.Resolved) error {
	// Each store opens only when the profile needs it.
	if resolved.HasProvider() {
		return nil
	}
	if resolved.OAuthProvider != "" {
		if err := signInDestination(resolved); err != nil {
			return err
		}
		store, err := oauthStore()
		if err != nil {
			return err
		}
		llmconfig.WireOAuth(resolved, store)
		return nil
	}
	// A configuration without a profile has no saved key.
	name, ok := keyName(cfg, resolved.Profile)
	if !ok {
		return nil
	}
	// A saved key serves only its own address.
	if strings.TrimRight(resolved.BaseURL, "/") != ownEndpoint(cfg.Profiles[resolved.Profile]) {
		return nil
	}
	store, err := keyStore()
	if err != nil {
		return fmt.Errorf("nib: saved API keys: %w", err)
	}
	if key := strings.TrimSpace(store.Get(name)); key != "" {
		resolved.SetAPIKey(key)
	}
	return nil
}

// signInHosts is where a sign-in sent to base_url may go.
var signInHosts = map[string]string{string(oauth.ProviderCopilot): "githubcopilot.com"}

// signInDestination refuses a sign-in sent outside its provider's hosts.
func signInDestination(r *llmconfig.Resolved) error {
	domain, ok := signInHosts[r.OAuthProvider]
	if !ok {
		return nil
	}
	u, err := url.Parse(r.BaseURL)
	if err == nil && u.Scheme == "https" && (u.Hostname() == domain || strings.HasSuffix(u.Hostname(), "."+domain)) {
		return nil
	}
	return fmt.Errorf("nib: profile %s would send its %s sign-in to %s; it is sent only to %s over https",
		r.Profile, r.OAuthProvider, r.BaseURL, domain)
}

// keyName is profile's saved-key name: its name and own endpoint.
func keyName(cfg *llmconfig.Config, profile string) (string, bool) {
	p, ok := cfg.Profiles[profile]
	if !ok {
		return "", false
	}
	return boundName(profile, ownEndpoint(p)), true
}

// boundName is the key store's name for profile at endpoint.
func boundName(profile, endpoint string) string {
	// The name is escaped, so the first @ ends it.
	return url.QueryEscape(profile) + "@" + endpoint
}

// ownEndpoint is p's own address, trailing slashes trimmed.
func ownEndpoint(p llmconfig.Profile) string {
	return strings.TrimRight(cmp.Or(p.BaseURL, llmconfig.DefaultBaseURL), "/")
}

// keyStore opens the person's saved API keys.
func keyStore() (*oauth.KeyStore, error) {
	path, err := oauth.DefaultKeyStorePath()
	if err != nil {
		return nil, err
	}
	return oauth.NewKeyStore(path)
}

// ProfileState is one model profile and whether it can run.
type ProfileState struct {
	// Name is the profile's name.
	Name string
	// Model is the model the profile runs.
	Model string
	// SignIn reports a profile that signs in with [Login].
	SignIn bool
	// Ready reports that the profile has its credentials.
	Ready bool
	// Active reports the profile sessions start with.
	Active bool
	// Fault says what stops the profile, missing credentials aside.
	Fault string
}

// Profiles lists dir's model profiles and their readiness.
func Profiles(dir string) []ProfileState {
	cfg, resolved := llmconfig.Resolve(dir)
	first := start(cfg, resolved).Profile
	// A profile named env is not the profile-less configuration.
	if first == llmconfig.EnvProfile && cfg.Active != first {
		first = ""
	}
	var states []ProfileState
	for _, name := range cfg.ProfileNames() {
		r := llmconfig.ResolveNamed(cfg, name)
		state := ProfileState{
			Name: name, Model: r.Model, SignIn: r.OAuthProvider != "", Active: name == first,
		}
		// An unreadable store or bad setting is the profile's fault.
		if err := cmp.Or(attach(cfg, r), r.Validate()); err != nil {
			state.Fault = err.Error()
		}
		state.Ready = r.HasProvider()
		states = append(states, state)
	}
	return states
}

// UseProfile resolves dir's named profile as sessions start on it.
func UseProfile(dir, name string) (*llmconfig.Resolved, error) {
	cfg, _ := llmconfig.Resolve(dir)
	r := llmconfig.ResolveNamed(cfg, name)
	if r == nil {
		return nil, unknownProfile(cfg, name)
	}
	return r, attach(cfg, r)
}

// SaveKey stores an API key for dir's named key profile.
func SaveKey(dir, profile, key string) error {
	endpoint, err := KeyEndpoint(dir, profile)
	if err != nil {
		return err
	}
	return SaveKeyAt(dir, profile, endpoint, key)
}

// KeyEndpoint is the address dir's profile saves keys for.
func KeyEndpoint(dir, profile string) (string, error) {
	cfg, _ := llmconfig.Resolve(dir)
	return keyEndpoint(cfg, profile)
}

// SaveKeyAt stores the key only while profile still has endpoint.
func SaveKeyAt(dir, profile, endpoint, key string) error {
	cfg, _ := llmconfig.Resolve(dir)
	now, err := keyEndpoint(cfg, profile)
	if err != nil {
		return err
	}
	if now != endpoint {
		return fmt.Errorf("nib: profile %s moved from %s to %s meanwhile; the key was not saved", profile, endpoint, now)
	}
	store, err := keyStore()
	if err != nil {
		return fmt.Errorf("nib: %w", err)
	}
	if err := store.Put(boundName(profile, endpoint), key); err != nil {
		return fmt.Errorf("nib: %w", err)
	}
	return nil
}

// keyEndpoint is profile's address, or why it takes no key.
func keyEndpoint(cfg *llmconfig.Config, profile string) (string, error) {
	r := llmconfig.ResolveNamed(cfg, profile)
	switch {
	case r == nil:
		return "", unknownProfile(cfg, profile)
	case profile == llmconfig.EnvProfile:
		return "", fmt.Errorf("nib: a profile named %s cannot hold a saved key: rename the profile", profile)
	case r.OAuthProvider != "":
		return "", fmt.Errorf("nib: profile %s signs in and takes no key", profile)
	}
	return ownEndpoint(cfg.Profiles[profile]), nil
}

// unknownProfile is the error for a name no profile has.
func unknownProfile(cfg *llmconfig.Config, name string) error {
	if cfg.Dropped(name) {
		return fmt.Errorf("nib: profile %q: %w", name, cfg.Untrusted())
	}
	return fmt.Errorf("nib: no model profile is named %q (profiles: %s)", name, strings.Join(cfg.ProfileNames(), ", "))
}

// oauthStore opens the person's OAuth tokens at their default path.
func oauthStore() (*oauth.Store, error) {
	path, err := oauth.DefaultStorePath()
	if err != nil {
		return nil, fmt.Errorf("nib: resolve OAuth store path: %w", err)
	}
	store, err := oauth.NewStore(path)
	if err != nil {
		return nil, fmt.Errorf("nib: open OAuth store at %s: %w", path, err)
	}
	return store, nil
}

// signInWait bounds how long a sign-in may take.
const signInWait = 15 * time.Minute

// LoginOptions says how a sign-in reaches the person.
type LoginOptions struct {
	// Notify tells the person what to do.
	Notify func(msg string)
}

// SignIns returns dir's model profiles that [Login] accepts.
func SignIns(dir string) []string {
	cfg, _ := llmconfig.Resolve(dir)
	var names []string
	for _, name := range cfg.ProfileNames() {
		if r := llmconfig.ResolveNamed(cfg, name); r != nil && r.OAuthProvider != "" {
			names = append(names, name)
		}
	}
	return names
}

// Login signs the person in to profile's OAuth provider.
func Login(ctx context.Context, dir, profile string, opts LoginOptions) error {
	cfg, _ := llmconfig.Resolve(dir)
	r := llmconfig.ResolveNamed(cfg, profile)
	if r == nil {
		return unknownProfile(cfg, profile)
	}
	if r.OAuthProvider == "" {
		return fmt.Errorf("nib: profile %s uses an API key, not a sign-in: set %s", profile, cmp.Or(cfg.Profiles[profile].APIKeyEnv, llmconfig.DefaultKeyEnv))
	}
	// An invalid profile is refused before the flow starts.
	if err := r.Validate(); err != nil {
		return fmt.Errorf("nib: %w", err)
	}
	if err := signInDestination(r); err != nil {
		return err
	}
	store, err := oauthStore()
	if err != nil {
		return err
	}
	var callbacks oauth.FlowCallbacks
	if notify := opts.Notify; notify != nil {
		callbacks.OnBrowserOpen = func(u string) { notify("If the browser does not open, visit: " + u) }
		callbacks.OnDeviceCode = func(dc *oauth.DeviceCode) {
			notify(fmt.Sprintf("Visit %s and enter the code %s", dc.VerificationURI, dc.UserCode))
		}
	}
	ctx, cancel := context.WithTimeout(ctx, signInWait)
	defer cancel()
	return oauth.Login(ctx, store, oauth.ProviderID(r.OAuthProvider), &callbacks)
}
