package llm

import (
	"context"
	"net/http"
)

// Auth sets authentication headers on requests to LLM providers.
type Auth interface {
	// Authenticate adds auth headers to the request.
	Authenticate(ctx context.Context, req *http.Request) error
}

// StaticKeyAuth implements Auth with a fixed API key.
type StaticKeyAuth string

// Authenticate sets Authorization: Bearer with the static key.
func (k StaticKeyAuth) Authenticate(_ context.Context, req *http.Request) error {
	if k != "" {
		req.Header.Set("Authorization", "Bearer "+string(k))
	}
	return nil
}
