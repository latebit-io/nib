// Package budget counts session tokens and parses the cap.
package budget

import (
	"fmt"
	"strconv"

	"github.com/latebit-io/nib/ai/llm"
)

// Session holds accumulated token consumption across an agent run.
type Session struct {
	// TotalPromptTokens is the sum of provider-reported input tokens.
	TotalPromptTokens int
	// TotalCompletionTokens is the sum of provider-reported output tokens.
	TotalCompletionTokens int
	// TotalCachedTokens is the sum of provider-reported cached input tokens.
	TotalCachedTokens int
	// TotalCacheWriteTokens sums the provider-reported cache-write input tokens.
	TotalCacheWriteTokens int
	// Turns is the number of completed turns.
	Turns int
}

// AddUsage adds one LLM call's usage to the totals.
func (s *Session) AddUsage(usage *llm.Usage) {
	if usage == nil {
		return
	}
	s.TotalPromptTokens += usage.PromptTokens
	s.TotalCompletionTokens += usage.CompletionTokens
	s.TotalCachedTokens += usage.CachedTokens
	s.TotalCacheWriteTokens += usage.CacheWriteTokens
}

// Total returns the session's input and output tokens together.
func (s Session) Total() int {
	return s.TotalPromptTokens + s.TotalCachedTokens + s.TotalCacheWriteTokens + s.TotalCompletionTokens
}

// ParseEnvCap reads a token cap from an environment value.
func ParseEnvCap(raw string) (limit int, err error) {
	if raw == "" {
		return 0, nil
	}
	n, convErr := strconv.Atoi(raw)
	if convErr != nil {
		return 0, fmt.Errorf("budget: invalid token budget %q: expected an integer token count", raw)
	}
	return max(n, 0), nil
}
