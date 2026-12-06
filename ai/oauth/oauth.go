// Package oauth implements OAuth authentication flows for LLM providers.
package oauth

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// ProviderID identifies an OAuth provider for storage and flows.
type ProviderID string

const (
	// ProviderOpenAI is the ChatGPT/Codex OAuth provider.
	ProviderOpenAI ProviderID = "openai"
	// ProviderCopilot is the GitHub Copilot OAuth provider.
	ProviderCopilot ProviderID = "copilot"
)

// Token holds OAuth credentials with expiry metadata.
type Token struct {
	// AccessToken is the bearer token used for API requests.
	AccessToken string `json:"access_token"`
	// RefreshToken is used to obtain new access tokens (OpenAI only).
	RefreshToken string `json:"refresh_token,omitempty"`
	// ExpiresAt is when the access token expires. Zero means unknown/never.
	ExpiresAt time.Time `json:"expires_at,omitempty"`
	// AccountID is the ChatGPT account ID (OpenAI only).
	AccountID string `json:"account_id,omitempty"`
}

// Valid reports whether the token is non-empty and unexpired.
func (t *Token) Valid() bool {
	if t == nil || t.AccessToken == "" {
		return false
	}
	if t.ExpiresAt.IsZero() {
		return true
	}
	return time.Now().Add(30 * time.Second).Before(t.ExpiresAt)
}

// Usable reports whether the token is valid or refreshable.
func (t *Token) Usable() bool {
	return t.Valid() || (t != nil && t.RefreshToken != "")
}

// TokenSource provides access tokens, refreshing as needed.
type TokenSource interface {
	// Token returns a valid token, refreshing an expired one.
	Token(ctx context.Context) (*Token, error)
}

// Authenticator sets auth headers from an OAuth token source.
type Authenticator struct {
	source TokenSource
}

// NewAuthenticator creates an Authenticator that uses the given TokenSource.
func NewAuthenticator(source TokenSource) *Authenticator {
	return &Authenticator{source: source}
}

// Authenticate sets the Authorization header on the given request.
func (a *Authenticator) Authenticate(ctx context.Context, req *http.Request) error {
	tok, err := a.source.Token(ctx)
	if err != nil {
		return err
	}
	if tok == nil || tok.AccessToken == "" {
		return fmt.Errorf("oauth: token source returned empty token")
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	if tok.AccountID != "" {
		req.Header.Set("ChatGPT-Account-Id", tok.AccountID)
	}
	return nil
}

// Ready reports whether a token can be produced now.
func (a *Authenticator) Ready(ctx context.Context) error {
	_, err := a.source.Token(ctx)
	return err
}

// invalidatableSource is a [TokenSource] able to discard its credential.
type invalidatableSource interface {
	Invalidate() error
}

// Invalidate discards the credential if the source supports it.
func (a *Authenticator) Invalidate() {
	inv, ok := a.source.(invalidatableSource)
	if !ok {
		return
	}
	if err := inv.Invalidate(); err != nil {
		slog.Warn("oauth: token invalidation failed", "err", err)
	}
}

// DeviceCode holds the response from a device authorization request.
type DeviceCode struct {
	// DeviceCode is the code sent to the token endpoint.
	DeviceCode string
	// UserCode is the code the user enters in the browser.
	UserCode string
	// VerificationURI is where the user enters the code.
	VerificationURI string
	// Interval is the polling interval in seconds.
	Interval int
	// ExpiresIn is the device code's lifetime in seconds.
	ExpiresIn int
}

// FlowCallbacks lets callers receive progress updates from OAuth flows.
type FlowCallbacks struct {
	// OnBrowserOpen gets the sign-in URL before the browser opens.
	OnBrowserOpen func(url string)
	// OnDeviceCode gets the code the person enters.
	OnDeviceCode func(code *DeviceCode)
	// OnSuccess is called when authentication succeeds.
	OnSuccess func(provider ProviderID)
	// OnError is called when authentication fails.
	OnError func(provider ProviderID, err error)
}
