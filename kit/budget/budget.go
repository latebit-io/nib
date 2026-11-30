// Package budget holds the token accounting of a session ([Session])
// and the parsing of its cap ([ParseEnvCap]). Enforcement is kit/meter's.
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
	// TotalCacheWriteTokens is the sum of provider-reported cache-write
	// input tokens (disjoint from prompt and cached).
	TotalCacheWriteTokens int
	// Turns is the number of completed turns.
	Turns int
}

// AddUsage folds one LLM call's provider-reported usage into the
// session totals. A nil usage is a no-op. Turns is not touched — the
// caller decides what constitutes a turn.
func (s *Session) AddUsage(usage *llm.Usage) {
	if usage == nil {
		return
	}
	s.TotalPromptTokens += usage.PromptTokens
	s.TotalCompletionTokens += usage.CompletionTokens
	s.TotalCachedTokens += usage.CachedTokens
	s.TotalCacheWriteTokens += usage.CacheWriteTokens
}

// Total returns every token the session was charged for: the three
// input categories, which [llm.Usage] documents as disjoint, and the output.
func (s Session) Total() int {
	return s.TotalPromptTokens + s.TotalCachedTokens + s.TotalCacheWriteTokens + s.TotalCompletionTokens
}

// ParseEnvCap reads a token cap from an environment value: empty, zero
// or negative is no cap (0). A value that is not an integer is an error,
// so a typo such as "2m" cannot leave the cap off without a word.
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
