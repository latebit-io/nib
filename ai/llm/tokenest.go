package llm

import "encoding/json"

// EstimateTokens returns a rough token count for a string.
func EstimateTokens(s string) int {
	return (len(s) + 3) / 4
}

// InputEstimate holds a request's estimated token counts per category.
type InputEstimate struct {
	// System is the estimated system prompt tokens.
	System int
	// Tools is the estimated tool definition tokens.
	Tools int
	// History estimates messages between the system prompt and New.
	History int
	// New estimates user/tool messages added since the last turn.
	New int
	// Total is the sum of all categories.
	Total int
}

// EstimateMessageTokens estimates a request's tokens per category.
func EstimateMessageTokens(messages []Message, tools []ToolDef) InputEstimate {
	var est InputEstimate

	// Tools — serialize to get a realistic size estimate.
	if len(tools) > 0 {
		if data, err := json.Marshal(tools); err == nil {
			est.Tools = EstimateTokens(string(data))
		}
	}

	if len(messages) == 0 {
		est.Total = est.Tools
		return est
	}

	// System prompt — always first message if role is "system".
	start := 0
	if messages[0].Role == "system" {
		est.System = estimateMessage(messages[0])
		start = 1
	}

	// New content is everything after the last assistant message.
	newStart := findNewContentStart(messages, start)

	// History = everything between system and new content.
	for i := start; i < newStart; i++ {
		est.History += estimateMessage(messages[i])
	}

	// New content = everything from newStart onward.
	for i := newStart; i < len(messages); i++ {
		est.New += estimateMessage(messages[i])
	}

	est.Total = est.System + est.Tools + est.History + est.New
	return est
}

// findNewContentStart returns the index where new content begins.
func findNewContentStart(messages []Message, start int) int {
	lastAssistant := -1
	for i := start; i < len(messages); i++ {
		if messages[i].Role == "assistant" {
			lastAssistant = i
		}
	}
	if lastAssistant < 0 {
		return start // no assistant yet — everything is new (first turn)
	}
	return lastAssistant + 1
}

// estimateMessage estimates one message's tokens, role overhead included.
func estimateMessage(m Message) int {
	tokens := 4 // per-message overhead (role, separators)
	tokens += EstimateTokens(m.Content)
	tokens += len(m.Images) * imageTokens
	for _, tc := range m.ToolCalls {
		tokens += EstimateTokens(tc.Function.Name)
		tokens += EstimateTokens(tc.Function.Arguments)
	}
	return tokens
}
