package nib

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/ai/oauth"
)

// ResolveProvider resolves the model profile for dir, attaching the
// OAuth token or saved API key it signs in with. The Resolved comes
// back even with an error, so a host can name what is missing.
func ResolveProvider(dir string) (*llmconfig.Resolved, error) {
	_, resolved := llmconfig.Resolve(dir)
	// Each store is opened only when the profile needs it: a corrupt
	// file must not break a session that has its credentials elsewhere.
	switch {
	case resolved.OAuthProvider != "":
		store, err := oauthStore()
		if err != nil {
			return resolved, err
		}
		llmconfig.WireOAuth(resolved, store)
	case !resolved.HasProvider():
		if _, err := llmconfig.WireDefaultKeyStore(resolved); err != nil {
			return resolved, fmt.Errorf("nib: saved API keys: %w", err)
		}
	}
	return resolved, nil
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

// signInWait bounds a sign-in: a browser flow otherwise holds its
// callback port for as long as the person stays away.
const signInWait = 15 * time.Minute

// LoginOptions says how a sign-in reaches the person.
type LoginOptions struct {
	// Notify tells the person what to do: the address to open, or the
	// code to enter. A code sign-in cannot run without it.
	Notify func(msg string)
}

// SignIns returns the model profiles, as resolved for dir, that take a
// sign-in and not an API key: the ones [Login] accepts.
func SignIns(dir string) []string {
	cfg, _ := llmconfig.Resolve(dir)
	var names []string
	for _, name := range cfg.ProfileNames() {
		if r := llmconfig.ResolveProfile(cfg, name); r != nil && r.OAuthProvider != "" {
			names = append(names, name)
		}
	}
	return names
}

// Login signs the person in to the OAuth provider of the model profile
// named profile, as resolved for dir, and keeps the token where
// [ResolveProvider] finds it. A profile that uses an API key, or one a
// session would refuse, is an error.
func Login(ctx context.Context, dir, profile string, opts LoginOptions) error {
	cfg, _ := llmconfig.Resolve(dir)
	r := llmconfig.ResolveProfile(cfg, profile)
	if r == nil {
		return fmt.Errorf("nib: no model profile is named %q (profiles: %s)", profile, strings.Join(cfg.ProfileNames(), ", "))
	}
	if r.OAuthProvider == "" {
		return fmt.Errorf("nib: profile %s uses an API key, not a sign-in: set %s", profile, r.APIKeyEnv)
	}
	// Refused before the flow: a sign-in replaces the saved one, and a
	// session would refuse this profile anyway.
	if err := r.Validate(); err != nil {
		return fmt.Errorf("nib: %w", err)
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
