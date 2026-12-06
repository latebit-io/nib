package llm

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// CompactMessages copies messages, truncating old tool results.
func CompactMessages(messages []Message, keepTurns, minBytes int) ([]Message, bool) {
	if len(messages) < 3 || keepTurns < 1 {
		return messages, false
	}

	// Find user message indices (skip system message at 0).
	var userIndices []int
	for i := 1; i < len(messages); i++ {
		if messages[i].Role == "user" {
			userIndices = append(userIndices, i)
		}
	}

	// Not enough turns to compact — keep everything.
	if len(userIndices) <= keepTurns {
		return messages, false
	}

	// The keep boundary: everything from this index onward is preserved.
	keepFrom := userIndices[len(userIndices)-keepTurns]

	// Map tool-call IDs to names within the compactable region.
	toolNames := buildToolNameMap(messages[1:keepFrom])

	// Copy messages, truncating old tool results.
	result := make([]Message, len(messages))
	result[0] = messages[0] // system prompt — never touch
	compacted := false
	for i := 1; i < len(messages); i++ {
		if i >= keepFrom {
			result[i] = messages[i]
			continue
		}
		m := messages[i]
		if m.Role == "tool" && (len(m.Content) > minBytes || len(m.Images) > 0) {
			content := m.Content
			if len(content) > minBytes {
				content = truncateToolResult(toolNames[m.ToolCallID], content)
			}
			if n := len(m.Images); n > 0 {
				content += fmt.Sprintf("\n[%d image(s) removed to save context]", n)
			}
			m = Message{Role: "tool", ToolCallID: m.ToolCallID, Content: content}
			compacted = true
		}
		result[i] = m
	}

	if !compacted {
		return messages, false
	}
	return result, true
}

// buildToolNameMap maps tool call IDs to their function names.
func buildToolNameMap(messages []Message) map[string]string {
	m := make(map[string]string)
	for _, msg := range messages {
		for _, tc := range msg.ToolCalls {
			m[tc.ID] = tc.Function.Name
		}
	}
	return m
}

// truncateToolResult returns a stub: first line plus size note.
func truncateToolResult(toolName, content string) string {
	lines := strings.Count(content, "\n") + 1
	chars := utf8.RuneCountInString(content)

	var b strings.Builder
	if toolName != "" {
		fmt.Fprintf(&b, "[%s — ", toolName)
	} else {
		b.WriteString("[tool result — ")
	}
	fmt.Fprintf(&b, "%d lines, %d chars, truncated]\n", lines, chars)

	// A short first line of multi-line content is kept.
	if first, _, ok := strings.Cut(content, "\n"); ok && len(first) <= 200 {
		b.WriteString(first)
	}

	return b.String()
}
