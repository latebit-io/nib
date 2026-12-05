package llm

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// assertSystemCached checks the system message has cache_control content blocks.
func assertSystemCached(t *testing.T, cms []cachingMessage, origContent string) {
	t.Helper()
	if len(cms) == 0 {
		t.Fatal("expected messages but got none")
	}
	blocks, ok := cms[0].Content.([]contentBlock)
	if !ok {
		t.Fatalf("system content type = %T, want []contentBlock", cms[0].Content)
	}
	if len(blocks) != 1 || blocks[0].CacheControl == nil {
		t.Error("system message should have cache_control")
	}
	if blocks[0].Text != origContent {
		t.Errorf("system text = %q, want %q", blocks[0].Text, origContent)
	}
}

// assertPenultimateCached checks the second-to-last message has cache_control.
func assertPenultimateCached(t *testing.T, cms []cachingMessage) {
	t.Helper()
	idx := len(cms) - 2
	blocks, ok := cms[idx].Content.([]contentBlock)
	if !ok {
		t.Fatalf("penultimate content type = %T, want []contentBlock", cms[idx].Content)
	}
	if len(blocks) != 1 || blocks[0].CacheControl == nil {
		t.Error("penultimate message should have cache_control")
	}
}

// assertLastNotCached checks the last message is a plain string, not content blocks.
func assertLastNotCached(t *testing.T, cms []cachingMessage) {
	t.Helper()
	last := cms[len(cms)-1]
	if _, ok := last.Content.([]contentBlock); ok {
		t.Error("last message should not have content blocks (should be plain string)")
	}
}

// assertToolsCached checks only the last tool has cache_control.
func assertToolsCached(t *testing.T, cts []cachingToolDef) {
	t.Helper()
	if len(cts) == 0 {
		t.Fatal("expected tools but got none")
	}
	if cts[len(cts)-1].CacheControl == nil {
		t.Error("last tool should have cache_control")
	}
	for i := 0; i < len(cts)-1; i++ {
		if cts[i].CacheControl != nil {
			t.Errorf("tool[%d] should not have cache_control", i)
		}
	}
}

func TestAnnotateCacheBreakpoints(t *testing.T) {
	tests := []struct {
		name           string
		messages       []Message
		tools          []ToolDef
		wantSysCached  bool
		wantPenCached  bool
		wantToolCached bool
	}{
		{
			name: "system and penultimate cached in multi-turn",
			messages: []Message{
				{Role: "system", Content: "You are helpful."},
				{Role: "user", Content: "Hello"},
				{Role: "assistant", Content: "Hi there!"},
				{Role: "user", Content: "New question"},
			},
			tools: []ToolDef{
				{Type: "function", Function: FunctionDef{Name: "read_file"}},
				{Type: "function", Function: FunctionDef{Name: "edit_file"}},
			},
			wantSysCached:  true,
			wantPenCached:  true,
			wantToolCached: true,
		},
		{
			name: "two messages: system cached, no penultimate",
			messages: []Message{
				{Role: "system", Content: "System prompt"},
				{Role: "user", Content: "First message"},
			},
			wantSysCached: true,
		},
		{
			name: "single message: system cached only",
			messages: []Message{
				{Role: "system", Content: "System prompt"},
			},
			wantSysCached: true,
		},
		{
			name: "empty messages and tools",
		},
		{
			name: "tools cached even with minimal messages",
			messages: []Message{
				{Role: "system", Content: "Sys"},
				{Role: "user", Content: "Hi"},
			},
			tools: []ToolDef{
				{Type: "function", Function: FunctionDef{Name: "only_tool"}},
			},
			wantSysCached:  true,
			wantToolCached: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cms, cts := annotateCacheBreakpoints(tt.messages, tt.tools)

			if tt.wantSysCached {
				assertSystemCached(t, cms, tt.messages[0].Content)
			}
			if tt.wantPenCached && len(cms) >= 3 {
				assertPenultimateCached(t, cms)
			}
			if len(cms) > 1 {
				assertLastNotCached(t, cms)
			}
			if tt.wantToolCached {
				assertToolsCached(t, cts)
			}
		})
	}
}

func TestAnnotateCacheBreakpointsPreservesFields(t *testing.T) {
	messages := []Message{
		{Role: "system", Content: "sys"},
		{Role: "assistant", Content: "response", ToolCalls: []ToolCall{
			{ID: "tc1", Type: "function", Function: FunctionCall{Name: "read_file", Arguments: "{}"}},
		}},
		{Role: "tool", ToolCallID: "tc1", Content: "file contents"},
		{Role: "user", Content: "next question"},
	}
	tools := []ToolDef{
		{Type: "function", Function: FunctionDef{Name: "read_file", Description: "Read a file"}},
	}

	cms, cts := annotateCacheBreakpoints(messages, tools)

	if len(cms[1].ToolCalls) != 1 || cms[1].ToolCalls[0].ID != "tc1" {
		t.Error("assistant message tool calls not preserved")
	}
	if cms[2].ToolCallID != "tc1" {
		t.Errorf("tool message ToolCallID = %q, want tc1", cms[2].ToolCallID)
	}
	if cts[0].Function.Name != "read_file" {
		t.Errorf("tool name = %q, want read_file", cts[0].Function.Name)
	}
	if cts[0].Function.Description != "Read a file" {
		t.Errorf("tool description = %q", cts[0].Function.Description)
	}
}

func TestCachingChatRequestJSON(t *testing.T) {
	messages := []Message{
		{Role: "system", Content: "You are helpful."},
		{Role: "user", Content: "Hello"},
		{Role: "assistant", Content: "Hi!"},
		{Role: "user", Content: "Question"},
	}
	tools := []ToolDef{
		{Type: "function", Function: FunctionDef{Name: "test_tool"}},
	}

	cms, cts := annotateCacheBreakpoints(messages, tools)
	req := cachingChatRequest{
		Model:    "anthropic/claude-sonnet-4",
		Messages: cms,
		Stream:   true,
		Tools:    cts,
	}

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal raw: %v", err)
	}

	var msgs []map[string]json.RawMessage
	if err := json.Unmarshal(raw["messages"], &msgs); err != nil {
		t.Fatalf("unmarshal messages: %v", err)
	}

	// System message content should be an array of content blocks.
	var sysContent []map[string]any
	if err := json.Unmarshal(msgs[0]["content"], &sysContent); err != nil {
		t.Fatalf("system content should be array: %v", err)
	}
	if len(sysContent) != 1 {
		t.Fatalf("system content blocks = %d, want 1", len(sysContent))
	}
	if sysContent[0]["type"] != "text" {
		t.Errorf("system block type = %v, want text", sysContent[0]["type"])
	}
	cc, ok := sysContent[0]["cache_control"].(map[string]any)
	if !ok {
		t.Fatal("system block missing cache_control")
	}
	if cc["type"] != "ephemeral" {
		t.Errorf("cache_control type = %v, want ephemeral", cc["type"])
	}

	// Last message content should be a plain string.
	var lastContent string
	if err := json.Unmarshal(msgs[3]["content"], &lastContent); err != nil {
		t.Fatalf("last message content should be string: %v", err)
	}
	if lastContent != "Question" {
		t.Errorf("last content = %q, want Question", lastContent)
	}

	// Tool should have cache_control.
	var rawTools []map[string]json.RawMessage
	if err := json.Unmarshal(raw["tools"], &rawTools); err != nil {
		t.Fatalf("unmarshal tools: %v", err)
	}
	var toolCC map[string]string
	if err := json.Unmarshal(rawTools[0]["cache_control"], &toolCC); err != nil {
		t.Fatalf("tool cache_control: %v", err)
	}
	if toolCC["type"] != "ephemeral" {
		t.Errorf("tool cache_control type = %q", toolCC["type"])
	}
}

func TestCachingChatRequestJSON_AssistantToolCall(t *testing.T) {
	messages := []Message{
		{Role: "system", Content: "You are helpful."},
		{Role: "user", Content: "Read the file"},
		{Role: "assistant", Content: "", ToolCalls: []ToolCall{
			{ID: "tc_1", Type: "function", Function: FunctionCall{Name: "read_file", Arguments: `{"path":"main.go"}`}},
		}},
		{Role: "tool", ToolCallID: "tc_1", Content: "package main"},
		{Role: "user", Content: "Now edit it"},
	}
	tools := []ToolDef{
		{Type: "function", Function: FunctionDef{Name: "read_file"}},
	}

	cms, cts := annotateCacheBreakpoints(messages, tools)
	req := cachingChatRequest{
		Model:    "anthropic/claude-sonnet-4",
		Messages: cms,
		Stream:   true,
		Tools:    cts,
	}

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var raw struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Assistant message (index 2): empty content + tool_calls present.
	var assistantRaw map[string]json.RawMessage
	if err := json.Unmarshal(raw.Messages[2], &assistantRaw); err != nil {
		t.Fatalf("unmarshal assistant: %v", err)
	}

	// Content field should be omitted entirely (matching Message's omitempty behavior).
	if _, hasContent := assistantRaw["content"]; hasContent {
		t.Errorf("assistant message should omit content field, got: %s", assistantRaw["content"])
	}

	// tool_calls must be present with the correct structure.
	tcRaw, ok := assistantRaw["tool_calls"]
	if !ok {
		t.Fatal("assistant message missing tool_calls field")
	}
	var toolCalls []map[string]any
	if err := json.Unmarshal(tcRaw, &toolCalls); err != nil {
		t.Fatalf("unmarshal tool_calls: %v", err)
	}
	if len(toolCalls) != 1 {
		t.Fatalf("tool_calls count = %d, want 1", len(toolCalls))
	}
	if toolCalls[0]["id"] != "tc_1" {
		t.Errorf("tool_call id = %v, want tc_1", toolCalls[0]["id"])
	}

	// cache_control should NOT appear on the assistant message
	// (empty content is not converted to content blocks).
	if _, hasCacheControl := assistantRaw["cache_control"]; hasCacheControl {
		t.Error("assistant message should not have top-level cache_control")
	}

	// Tool result message (index 3) is penultimate — should be cached.
	var toolRaw map[string]json.RawMessage
	if err := json.Unmarshal(raw.Messages[3], &toolRaw); err != nil {
		t.Fatalf("unmarshal tool msg: %v", err)
	}
	var toolContent []map[string]any
	if err := json.Unmarshal(toolRaw["content"], &toolContent); err != nil {
		t.Fatalf("penultimate tool content should be array: %v", err)
	}
	if len(toolContent) != 1 {
		t.Fatalf("tool content blocks = %d, want 1", len(toolContent))
	}
	if _, ok := toolContent[0]["cache_control"]; !ok {
		t.Error("penultimate tool message should have cache_control")
	}
}

func TestNonCachingRequestOmitsCacheControl(t *testing.T) {
	req := chatRequest{
		Model: "test",
		Messages: []Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "hi"},
		},
		Stream: true,
		Tools: []ToolDef{
			{Type: "function", Function: FunctionDef{Name: "t"}},
		},
	}

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if s := string(data); strings.Contains(s, "cache_control") {
		t.Errorf("non-caching request should not contain cache_control: %s", s)
	}
}

func TestParseUsage(t *testing.T) {
	tests := []struct {
		name string
		raw  string // "" passes a nil usage
		want *Usage
	}{
		{name: "provider reported none"},
		{
			name: "no cache details",
			raw:  `{"prompt_tokens":100,"completion_tokens":50}`,
			want: &Usage{PromptTokens: 100, CompletionTokens: 50},
		},
		{
			// prompt_tokens is gross: the cached subset is split out.
			name: "cached subset of the prompt",
			raw:  `{"prompt_tokens":1000,"completion_tokens":200,"prompt_tokens_details":{"cached_tokens":800}}`,
			want: &Usage{PromptTokens: 200, CompletionTokens: 200, CachedTokens: 800},
		},
		{
			name: "whole prompt cached",
			raw:  `{"prompt_tokens":1000,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":1000}}`,
			want: &Usage{CompletionTokens: 1, CachedTokens: 1000},
		},
		{
			// A mis-report keeps the gross total instead of going negative.
			name: "cached above the prompt is dropped",
			raw:  `{"prompt_tokens":100,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":800}}`,
			want: &Usage{PromptTokens: 100, CompletionTokens: 1},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var in *sseUsage
			if tc.raw != "" {
				in = new(sseUsage)
				if err := json.Unmarshal([]byte(tc.raw), in); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
			}
			got := parseUsage(in)
			if got == nil || tc.want == nil {
				if got != tc.want {
					t.Errorf("parseUsage = %+v, want %+v", got, tc.want)
				}
				return
			}
			if *got != *tc.want {
				t.Errorf("parseUsage = %+v, want %+v", *got, *tc.want)
			}
		})
	}
}

func TestStreamOptionsInRequest(t *testing.T) {
	t.Run("non-caching request includes stream_options", func(t *testing.T) {
		req := chatRequest{
			Model:         "test",
			Messages:      []Message{{Role: "user", Content: "hi"}},
			Stream:        true,
			StreamOptions: includeUsage,
		}
		data, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if !strings.Contains(string(data), `"stream_options"`) {
			t.Error("request should include stream_options")
		}
		if !strings.Contains(string(data), `"include_usage":true`) {
			t.Error("stream_options should have include_usage:true")
		}
	})

	t.Run("caching request includes stream_options", func(t *testing.T) {
		req := cachingChatRequest{
			Model:         "test",
			Messages:      []cachingMessage{{Role: "user", Content: "hi"}},
			Stream:        true,
			StreamOptions: includeUsage,
		}
		data, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if !strings.Contains(string(data), `"include_usage":true`) {
			t.Error("caching request should have include_usage:true")
		}
	})
}

func TestSSEUsageParsing(t *testing.T) {
	// Simulate an SSE chunk with usage data embedded.
	raw := `{"choices":[{"delta":{"content":""},"finish_reason":"stop"}],"usage":{"prompt_tokens":1234,"completion_tokens":567,"prompt_tokens_details":{"cached_tokens":1000}}}`

	var chunk sseChunk
	if err := json.Unmarshal([]byte(raw), &chunk); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if chunk.Usage == nil {
		t.Fatal("Usage should be parsed from SSE chunk")
	}
	if chunk.Usage.PromptTokens != 1234 {
		t.Errorf("PromptTokens = %d, want 1234", chunk.Usage.PromptTokens)
	}
	if chunk.Usage.CompletionTokens != 567 {
		t.Errorf("CompletionTokens = %d, want 567", chunk.Usage.CompletionTokens)
	}
	if chunk.Usage.PromptDetails == nil {
		t.Fatal("PromptDetails should be parsed")
	}
	if chunk.Usage.PromptDetails.CachedTokens != 1000 {
		t.Errorf("CachedTokens = %d, want 1000", chunk.Usage.PromptDetails.CachedTokens)
	}

	usage := parseUsage(chunk.Usage)
	if usage.CachedTokens != 1000 {
		t.Errorf("parsed CachedTokens = %d, want 1000", usage.CachedTokens)
	}
}

// collectFinalEvent feeds a list of JSON chunk strings through
// s.handleChunk, then returns the terminal event the [DONE]/EOF path in
// readSSE would emit. handleChunk no longer emits Done on the finish_reason
// chunk (usage arrives in a separate trailing chunk), so the terminal event
// is built from accumulated state — mirroring readSSE.
func collectFinalEvent(t *testing.T, chunks []string) StreamEvent {
	t.Helper()
	ch := make(chan StreamEvent, len(chunks)+1)
	state := &sseStreamState{}
	for _, c := range chunks {
		if stop, err := state.handleChunk(context.Background(), c, ch); stop || err != nil {
			t.Fatalf("handleChunk(%s) = stop %v, err %v; want the stream to continue", c, stop, err)
		}
	}
	close(ch)
	return state.terminalEvent()
}

func TestAgentAPI_MaxTokensSerialization(t *testing.T) {
	tests := []struct {
		name       string
		maxTokens  int
		wantField  bool
		wantValue  int
		marshaling string
	}{
		{"zero omits max_tokens in chatRequest", 0, false, 0, "chat"},
		{"nonzero includes max_tokens in chatRequest", 32768, true, 32768, "chat"},
		{"zero omits max_tokens in cachingChatRequest", 0, false, 0, "caching"},
		{"nonzero includes max_tokens in cachingChatRequest", 65536, true, 65536, "caching"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var data []byte
			var err error
			switch tc.marshaling {
			case "chat":
				data, err = json.Marshal(chatRequest{Model: "m", MaxTokens: tc.maxTokens})
			case "caching":
				data, err = json.Marshal(cachingChatRequest{Model: "m", MaxTokens: tc.maxTokens})
			}
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			body := string(data)
			contains := strings.Contains(body, `"max_tokens"`)
			if contains != tc.wantField {
				t.Errorf("body=%s contains max_tokens=%v, want %v", body, contains, tc.wantField)
			}
			if tc.wantField && !strings.Contains(body, `"max_tokens":`+jsonInt(tc.wantValue)) {
				t.Errorf("body=%s missing max_tokens=%d", body, tc.wantValue)
			}
		})
	}
}

func TestAgentAPI_SetMaxTokens(t *testing.T) {
	a := NewAgentAPI("http://example", "m", StaticKeyAuth("k"), false, "")
	if got := a.MaxTokens(); got != 0 {
		t.Errorf("default MaxTokens = %d, want 0", got)
	}
	a.SetMaxTokens(32768)
	if got := a.MaxTokens(); got != 32768 {
		t.Errorf("MaxTokens after Set = %d, want 32768", got)
	}
}

func TestAnthropicAPI_SetMaxTokens(t *testing.T) {
	// Anthropic requires max_tokens on every request, so the default is
	// non-zero; SetMaxTokens overrides it for runtime escalation.
	a := NewAnthropicAPI("https://example", "m", AnthropicKeyAuth("k"), false, "")
	if got := a.MaxTokens(); got != anthropicDefaultMaxTokens {
		t.Errorf("default MaxTokens = %d, want %d", got, anthropicDefaultMaxTokens)
	}
	a.SetMaxTokens(65536)
	if got := a.MaxTokens(); got != 65536 {
		t.Errorf("MaxTokens after Set = %d, want 65536", got)
	}
}

func TestCodexAPI_SetMaxTokens(t *testing.T) {
	c := NewCodexAPI("m", StaticKeyAuth("k"), "")
	if got := c.MaxTokens(); got != 0 {
		t.Errorf("default MaxTokens = %d, want 0", got)
	}
	c.SetMaxTokens(32768)
	if got := c.MaxTokens(); got != 32768 {
		t.Errorf("MaxTokens after Set = %d, want 32768", got)
	}
}

func TestCodexRequest_MaxOutputTokensSerialization(t *testing.T) {
	// Omitted when zero so we preserve the provider default for callers
	// that never escalate.
	data, err := json.Marshal(responsesRequest{Model: "m"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(data), "max_output_tokens") {
		t.Errorf("zero value should omit max_output_tokens; got %s", data)
	}
	data, err = json.Marshal(responsesRequest{Model: "m", MaxOutputTokens: 32768})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(data), `"max_output_tokens":32768`) {
		t.Errorf("nonzero value should include max_output_tokens; got %s", data)
	}
}

// jsonInt formats an int the way encoding/json serializes it.
func jsonInt(v int) string {
	b, _ := json.Marshal(v) // int never fails to marshal
	return string(b)
}

func TestCodexHandleCompleted_PopulatesCachedTokens(t *testing.T) {
	// OpenAI's Responses API reports automatic prompt-cache hits via
	// usage.input_tokens_details.cached_tokens. handleCompleted must
	// surface that through Usage.CachedTokens so the TUI's cache-hit
	// indicator lights up for Codex sessions the same way it does for
	// Anthropic — AND must normalize Usage.PromptTokens to mean
	// "fresh uncached input only" (matching the Anthropic adapter's
	// semantics) so cross-provider downstream code (TUI total,
	// kit/budget, billing logs) does not need to branch on provider.
	tests := []struct {
		name        string
		inputTokens int // gross, as the API reports it (uncached + cached)
		details     *responsesInputTokensDetails
		outputTok   int
		wantCached  int
		wantPrompt  int // fresh-only after normalization
		wantOutput  int
	}{
		{
			name:        "cached tokens present — prompt normalized to fresh",
			inputTokens: 11500,
			details:     &responsesInputTokensDetails{CachedTokens: 8192},
			outputTok:   86,
			wantCached:  8192,
			wantPrompt:  11500 - 8192, // 3308 = fresh-only
			wantOutput:  86,
		},
		{
			name:        "details omitted leaves CachedTokens zero and PromptTokens unchanged",
			inputTokens: 11500,
			details:     nil,
			outputTok:   86,
			wantCached:  0,
			wantPrompt:  11500, // no cached subset to subtract
			wantOutput:  86,
		},
		{
			name:        "cached > input would underflow — clamp keeps prompt non-negative",
			inputTokens: 100,
			details:     &responsesInputTokensDetails{CachedTokens: 500},
			outputTok:   10,
			wantCached:  0,   // dropped on clamp
			wantPrompt:  100, // gross preserved as fresh fallback
			wantOutput:  10,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := &responsesStreamState{calls: map[int]*pendingCall{}}
			evt := responsesSSEEvent{
				Type: "response.completed",
				Response: &responsesResponse{
					Usage: &responsesUsage{
						InputTokens:        tc.inputTokens,
						OutputTokens:       tc.outputTok,
						InputTokensDetails: tc.details,
					},
				},
			}
			out, err := s.handleCompleted(evt)
			if err != nil || out == nil || !out.Done {
				t.Fatalf("handleCompleted = %+v, %v; want a Done event on response.completed", out, err)
			}
			if out == nil || out.Usage == nil {
				t.Fatalf("handleCompleted: nil Usage; out=%+v", out)
			}
			if out.Usage.CachedTokens != tc.wantCached {
				t.Errorf("CachedTokens = %d, want %d", out.Usage.CachedTokens, tc.wantCached)
			}
			if out.Usage.PromptTokens != tc.wantPrompt {
				t.Errorf("PromptTokens (fresh-only) = %d, want %d", out.Usage.PromptTokens, tc.wantPrompt)
			}
			if out.Usage.CompletionTokens != tc.wantOutput {
				t.Errorf("CompletionTokens = %d, want %d", out.Usage.CompletionTokens, tc.wantOutput)
			}
		})
	}
}

// TestCodexUsage_UnmarshalsInputTokensDetails verifies the wire-format
// decode path: handleCompleted only sees the deserialized struct, so a
// JSON-tag regression on InputTokensDetails would silently drop the
// cache hit before handleCompleted ever ran.
func TestCodexUsage_UnmarshalsInputTokensDetails(t *testing.T) {
	raw := []byte(`{"input_tokens":11500,"output_tokens":86,"input_tokens_details":{"cached_tokens":8192}}`)
	var u responsesUsage
	if err := json.Unmarshal(raw, &u); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if u.InputTokens != 11500 {
		t.Errorf("InputTokens = %d, want 11500", u.InputTokens)
	}
	if u.OutputTokens != 86 {
		t.Errorf("OutputTokens = %d, want 86", u.OutputTokens)
	}
	if u.InputTokensDetails == nil {
		t.Fatal("InputTokensDetails: nil, want populated")
	}
	if u.InputTokensDetails.CachedTokens != 8192 {
		t.Errorf("CachedTokens = %d, want 8192", u.InputTokensDetails.CachedTokens)
	}
}

func TestSSEChunk_TruncatedFinishReason(t *testing.T) {
	tests := []struct {
		name         string
		finishReason string
		wantTrunc    bool
	}{
		{"length triggers truncated flag", "length", true},
		{"stop is a clean finish", "stop", false},
		{"tool_calls is a clean finish", "tool_calls", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			chunk := `{"choices":[{"delta":{"content":"partial"},"finish_reason":"` + tc.finishReason + `"}]}`
			ev := collectFinalEvent(t, []string{chunk})
			if ev.Truncated != tc.wantTrunc {
				t.Errorf("Truncated = %v, want %v", ev.Truncated, tc.wantTrunc)
			}
		})
	}
}

// TestSSE_UsageFromTrailingChunk verifies the real OpenAI
// stream_options.include_usage wire behavior: the finish_reason chunk
// carries NO usage (choices present, usage absent), and usage arrives in a
// SEPARATE trailing chunk (choices:[]) emitted after it. The terminal event
// must carry that trailing usage rather than nil.
func TestSSE_UsageFromTrailingChunk(t *testing.T) {
	chunks := []string{
		// finish_reason chunk — no usage yet.
		`{"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`,
		// separate trailing usage-only chunk.
		`{"choices":[],"usage":{"prompt_tokens":1234,"completion_tokens":567,"prompt_tokens_details":{"cached_tokens":1000}}}`,
	}
	ev := collectFinalEvent(t, chunks)
	if !ev.Done {
		t.Fatal("terminal event should have Done=true")
	}
	if ev.Usage == nil {
		t.Fatal("usage from trailing chunk should be captured, got nil")
	}
	// 1234 gross prompt tokens, 1000 of them cached: 234 fresh.
	if ev.Usage.PromptTokens != 234 || ev.Usage.CompletionTokens != 567 {
		t.Errorf("Usage = %+v, want PromptTokens=234 CompletionTokens=567", ev.Usage)
	}
	if ev.Usage.CachedTokens != 1000 {
		t.Errorf("CachedTokens = %d, want 1000", ev.Usage.CachedTokens)
	}
	if ev.Truncated {
		t.Error("finish_reason=stop should not be truncated")
	}
}

// TestSSE_ToolArgOverflowEmitsError verifies a tool-argument payload-limit
// breach returns a terminal error (scanSSE surfaces it, not a silent close).
func TestSSE_ToolArgOverflowEmitsError(t *testing.T) {
	ch := make(chan StreamEvent, 4)
	state := &sseStreamState{}
	big := strings.Repeat("a", maxToolArgBytes+1)
	chunk := `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"f","arguments":"` + big + `"}}]}}]}`
	if _, err := state.handleChunk(context.Background(), chunk, ch); err == nil || !strings.Contains(err.Error(), "exceeded limits") {
		t.Fatalf("handleChunk err = %v; want the tool-call limit error", err)
	}
}

// TestAgentStream_Thinking: the reasoning relays stream, under either
// name, is thinking, beside the answer's own text.
func TestAgentStream_Thinking(t *testing.T) {
	for _, field := range []string{"reasoning_content", "reasoning"} {
		s := &sseStreamState{}
		ch := make(chan StreamEvent, 1)
		stop, err := s.handleChunk(context.Background(), `{"choices":[{"delta":{"content":"","`+field+`":"hmm"}}]}`, ch)
		if err != nil || stop {
			t.Fatalf("%s: handleChunk = %v, %v", field, stop, err)
		}
		if ev := <-ch; ev.Thinking != "hmm" || ev.Token != "" {
			t.Errorf("%s: event = %+v; want thinking only", field, ev)
		}
	}
}

// TestAgentStream_ReasoningNotText: reasoning in another shape than text
// is left out, and the chunk's answer text still streams.
func TestAgentStream_ReasoningNotText(t *testing.T) {
	s := &sseStreamState{}
	ch := make(chan StreamEvent, 1)
	if _, err := s.handleChunk(context.Background(), `{"choices":[{"delta":{"content":"hi","reasoning":{"text":"x"}}}]}`, ch); err != nil {
		t.Fatal(err)
	}
	if ev := <-ch; ev.Token != "hi" || ev.Thinking != "" {
		t.Errorf("event = %+v; want the text alone", ev)
	}
}
