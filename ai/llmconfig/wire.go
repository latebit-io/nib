package llmconfig

import (
	"context"
	"log/slog"
	"strings"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/oauth"
)

// WireOAuth attaches an OAuth authenticator to an OAuth profile.
func WireOAuth(resolved *Resolved, store *oauth.Store) bool {
	if resolved == nil || store == nil || resolved.OAuthProvider == "" {
		return false
	}
	// Validate the provider before probing the store.
	providerID := oauth.ProviderID(resolved.OAuthProvider)
	var tokenSource oauth.TokenSource
	switch providerID {
	case oauth.ProviderOpenAI:
		tokenSource = oauth.NewOpenAITokenSource(store)
	case oauth.ProviderCopilot:
		tokenSource = oauth.NewCopilotTokenSource(store)
	default:
		slog.Warn("llmconfig: unknown OAuth provider", "provider", resolved.OAuthProvider)
		return false
	}
	// An expired token with a refresh token stays wired.
	if !store.Get(providerID).Usable() {
		return false
	}
	resolved.Auth = oauth.NewAuthenticator(tokenSource)
	return true
}

// CheckAuth verifies the wired authenticator can mint credentials now.
func (r *Resolved) CheckAuth(ctx context.Context) error {
	if r == nil || r.Auth == nil {
		return nil
	}
	if cc, ok := r.Auth.(llm.CredentialChecker); ok {
		return cc.Ready(ctx)
	}
	return nil
}

// WireStoredKey gives resolved its profile's saved API key.
func WireStoredKey(resolved *Resolved, keyStore *oauth.KeyStore) bool {
	if resolved == nil || keyStore == nil || resolved.Profile == "" {
		return false
	}
	if resolved.HasProvider() || resolved.OAuthProvider != "" {
		return false
	}
	key := strings.TrimSpace(keyStore.Get(resolved.Profile))
	if key == "" {
		return false
	}
	resolved.SetAPIKey(key)
	return true
}

// WireDefaultKeyStore opens the default key store and applies [WireStoredKey].
func WireDefaultKeyStore(resolved *Resolved) (*oauth.KeyStore, error) {
	path, err := oauth.DefaultKeyStorePath()
	if err != nil {
		return nil, err
	}
	store, err := oauth.NewKeyStore(path)
	if err != nil {
		return nil, err
	}
	WireStoredKey(resolved, store)
	return store, nil
}
