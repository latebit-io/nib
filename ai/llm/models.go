package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// ModelInfo describes an available model from a provider.
type ModelInfo struct {
	// ID is the model identifier sent in API requests.
	ID string
	// Name is a human-readable label; it may equal ID.
	Name string
}

// ModelLister lists a provider's available models.
type ModelLister interface {
	// ListModels returns the models the authenticated account can use.
	ListModels(ctx context.Context) ([]ModelInfo, error)
}

// listModelsResponse is the OpenAI-compatible /models response shape.
type listModelsResponse struct {
	Data []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"data"`
}

// ListModels queries GET {baseURL}/models for available models.
func (a *AgentAPI) ListModels(ctx context.Context) ([]ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/models", nil)
	if err != nil {
		return nil, fmt.Errorf("llm: create request: %w", err)
	}
	if err := a.auth.Authenticate(ctx, req); err != nil {
		return nil, fmt.Errorf("llm: authenticate: %w", err)
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, keysOf(req).hide(fmt.Errorf("llm: list models: %w", err))
	}
	defer func() { _ = resp.Body.Close() }() // close error dropped

	if resp.StatusCode != http.StatusOK {
		// Drain the body; the error leaves it out.
		_, _ = io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("llm: list models: HTTP %d", resp.StatusCode)
	}

	var result listModelsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("llm: decode models response: %w", err)
	}

	models := make([]ModelInfo, len(result.Data))
	for i, m := range result.Data {
		name := m.Name
		if name == "" {
			name = m.ID
		}
		models[i] = ModelInfo{ID: m.ID, Name: name}
	}
	return models, nil
}
