package llm

import (
	"context"
	"encoding/json"
	"fmt"
)

// AuthError reports a provider rejecting the credentials (HTTP 401).
type AuthError struct {
	// Provider names the provider that rejected the credentials.
	Provider string
	// StatusCode is the HTTP status the provider returned.
	StatusCode int
	// Code is the provider's machine-readable error code, if any.
	Code string
	// Message is the provider's human-readable detail; may be empty.
	Message string
}

// Error names the provider, cause and recovery path.
func (e *AuthError) Error() string {
	detail := e.Message
	if e.Code != "" {
		if detail != "" {
			detail = e.Code + ": " + detail
		} else {
			detail = e.Code
		}
	}
	if detail == "" {
		detail = fmt.Sprintf("status %d", e.StatusCode)
	}
	return fmt.Sprintf("%s authentication failed (%s) — re-authenticate, then restart", e.Provider, detail)
}

// CredentialInvalidator is an optional [Auth] capability discarding rejected credentials.
type CredentialInvalidator interface {
	// Invalidate discards the current credential.
	Invalidate()
}

// CredentialChecker is an optional [Auth] capability confirming a credential.
type CredentialChecker interface {
	Ready(ctx context.Context) error
}

// parseAuthError builds an [AuthError] from a 401 response body.
func parseAuthError(provider string, statusCode int, body []byte) *AuthError {
	e := &AuthError{Provider: provider, StatusCode: statusCode}
	var envelope struct {
		Error apiError `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil {
		e.Code = string(envelope.Error.Code)
		e.Message = envelope.Error.Message
	}
	return e
}
