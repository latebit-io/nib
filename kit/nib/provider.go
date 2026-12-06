package nib

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/ai/oauth"
)

// ResolveProvider resolves dir's model profile and attaches its credentials.
func ResolveProvider(dir string) (*llmconfig.Resolved, error) {
	_, resolved := llmconfig.Resolve(dir)
	// Each store opens only when the profile needs it.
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
		if r := llmconfig.ResolveProfile(cfg, name); r != nil && r.OAuthProvider != "" {
			names = append(names, name)
		}
	}
	return names
}

// Login signs the person in to profile's OAuth provider.
func Login(ctx context.Context, dir, profile string, opts LoginOptions) error {
	cfg, _ := llmconfig.Resolve(dir)
	r := llmconfig.ResolveProfile(cfg, profile)
	if r == nil {
		return fmt.Errorf("nib: no model profile is named %q (profiles: %s)", profile, strings.Join(cfg.ProfileNames(), ", "))
	}
	if r.OAuthProvider == "" {
		return fmt.Errorf("nib: profile %s uses an API key, not a sign-in: set %s", profile, r.APIKeyEnv)
	}
	// An invalid profile is refused before the flow starts.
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
