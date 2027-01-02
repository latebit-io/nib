package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// CodexAPI implements Provider for the ChatGPT/Codex subscription endpoint.
type CodexAPI struct{ *responses }

var _ OutputCapEscalator = (*CodexAPI)(nil)

// codexProviderName labels errors and [AuthError.Provider].
const codexProviderName = "chatgpt"

// NewCodexAPI creates a CodexAPI for the ChatGPT Codex endpoint.
func NewCodexAPI(model string, auth Auth, effort Effort) *CodexAPI {
	r := newResponses(codexEndpoint, codexProviderName, model, auth, effort)
	// The ChatGPT backend refuses a request without instructions.
	r.instructions = "You are a helpful coding assistant."
	// Asks the ChatGPT backend for a reasoning summary.
	r.summary = "auto"
	return &CodexAPI{r}
}

// codexClientVersion is the Codex client version this adapter speaks.
const codexClientVersion = "0.200.0"

// Codex API endpoints.
const (
	codexEndpoint       = "https://chatgpt.com/backend-api/codex/responses"
	codexModelsEndpoint = "https://chatgpt.com/backend-api/codex/models?client_version=" + codexClientVersion
)

// ListModels queries the Codex models endpoint for available models.
func (c *CodexAPI) ListModels(ctx context.Context) ([]ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, codexModelsEndpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("codex: create models request: %w", err)
	}
	if err := c.auth.Authenticate(ctx, req); err != nil {
		return nil, fmt.Errorf("codex: authenticate: %w", err)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, keysOf(req).hide(fmt.Errorf("codex: list models: %w", err))
	}
	defer func() { _ = resp.Body.Close() }() // close error dropped

	if resp.StatusCode != http.StatusOK {
		// A 401 invalidates the token and returns an AuthError.
		if resp.StatusCode == http.StatusUnauthorized {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2048))
			if readErr != nil {
				// An unreadable body is dropped; the 401 still applies.
				body = nil
			}
			return nil, keysOf(req).hide(authFailure(codexProviderName, c.auth, resp.StatusCode, body))
		}
		// The body stays unread; the deferred Close releases it.
		return nil, fmt.Errorf("codex: list models: HTTP %d", resp.StatusCode)
	}

	var result struct {
		Models []struct {
			Slug        string `json:"slug"`
			DisplayName string `json:"display_name"`
			Visibility  string `json:"visibility"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("codex: decode models: %w", err)
	}

	// The endpoint already returns the account's models in priority order.
	models := make([]ModelInfo, 0, len(result.Models))
	for _, m := range result.Models {
		if m.Visibility == "hide" { // internal models (auto-review, reserve)
			continue
		}
		name := m.DisplayName
		if name == "" {
			name = m.Slug
		}
		models = append(models, ModelInfo{ID: m.Slug, Name: name})
	}
	return models, nil
}
