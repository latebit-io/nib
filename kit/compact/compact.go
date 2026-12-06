// Package compact trims tool output before each request.
package compact

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"unicode/utf8"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
)

const (
	// capBytes caps a tool result after its first request.
	capBytes = 4 << 10
	// markerReserve is the room kept for the marker within capBytes.
	markerReserve = 128
	// threshold is the history token estimate that starts reduction.
	threshold = 30_000
	// stubMinBytes is the smallest result worth reducing to a line.
	stubMinBytes = 200
)

// Trimmer holds how far the conversation has been reduced.
type Trimmer struct {
	exempt func(tool string) bool

	mu      sync.Mutex
	reduced int  // messages before this index have their results reduced
	now     bool // the next request moves the mark, however long the history
}

// New returns a Trimmer; exempt names tools left untouched.
func New(exempt func(tool string) bool) *Trimmer {
	return &Trimmer{exempt: exempt}
}

// Hooks returns the hook trimming each request's tool output.
func (t *Trimmer) Hooks() kit.Hooks {
	return kit.Hooks{TransformContext: t.transform}
}

// Now has the next request reduce every sent result.
func (t *Trimmer) Now() {
	t.mu.Lock()
	t.now = true
	t.mu.Unlock()
}

func (t *Trimmer) transform(_ context.Context, msgs []llm.Message) ([]llm.Message, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.reduced > len(msgs) {
		t.reduced = 0 // the conversation was cleared or replaced
	}
	// Results after the last assistant message go whole, once.
	seen := lastAssistant(msgs)
	out := t.apply(msgs, seen)
	if t.reduced < seen && (t.now || llm.EstimateMessageTokens(out, nil).History >= threshold) {
		slog.Info("compact: reducing older tool output", "messages", seen, "before", t.reduced, "asked", t.now)
		t.reduced = seen
		out = t.apply(msgs, seen)
	}
	t.now = false
	return out, nil
}

// lastAssistant returns the last assistant message's index, or 0.
func lastAssistant(msgs []llm.Message) int {
	for i := len(msgs) - 1; i > 0; i-- {
		if msgs[i].Role == "assistant" {
			return i
		}
	}
	return 0
}

// apply returns msgs with tool results before seen trimmed.
func (t *Trimmer) apply(msgs []llm.Message, seen int) []llm.Message {
	var out []llm.Message
	for i, m := range msgs[:seen] {
		if m.Role != "tool" {
			continue
		}
		content, images := m.Content, m.Images
		switch {
		case i < t.reduced && len(m.Content) > stubMinBytes:
			content = fmt.Sprintf("[%d bytes of output removed to save context; call the tool again if you need it]", len(m.Content))
		case len(m.Content) > capBytes:
			content = cut(m.Content)
		}
		// Reduced results lose their images too.
		if i < t.reduced && len(images) > 0 {
			content += fmt.Sprintf("\n[%d image(s) removed to save context; call the tool again if you need them]", len(images))
			images = nil
		}
		if content == m.Content {
			continue
		}
		if t.exempt != nil && t.exempt(toolOf(msgs[:i], m.ToolCallID)) {
			continue
		}
		if out == nil {
			out = slices.Clone(msgs)
		}
		out[i].Content, out[i].Images = content, images
	}
	if out == nil {
		return msgs
	}
	return out
}

// toolOf returns the tool name for callID, or "".
func toolOf(before []llm.Message, callID string) string {
	for i := len(before) - 1; i >= 0; i-- {
		for _, call := range before[i].ToolCalls {
			if call.ID == callID {
				return call.Function.Name
			}
		}
	}
	return ""
}

// cut keeps content's head and appends a truncation marker.
func cut(content string) string {
	end := capBytes - markerReserve
	// Backs off to a rune boundary.
	for end > 0 && !utf8.RuneStart(content[end]) {
		end--
	}
	return fmt.Sprintf("%s\n[truncated: %d original bytes, %d kept; call the tool again for the full content]",
		content[:end], len(content), end)
}
