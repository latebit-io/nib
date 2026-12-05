package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
)

// anthropicDefaultMaxTokens is the initial output-token cap for Anthropic
// requests. Anthropic's API requires max_tokens on every request. 16384 is
// conservative enough to work across all current Claude models while still
// leaving plenty of headroom for normal coding turns; the agent escalates
// via SetMaxTokens when a turn is truncated.
const anthropicDefaultMaxTokens = 16384

// AnthropicAPI implements Provider using the Anthropic Messages API.
// It translates the codebase's OpenAI-shaped Message/ToolCall types to the Anthropic
// content-block format and parses the Anthropic SSE streaming response.
type AnthropicAPI struct {
	auth          Auth
	baseURL       string
	model         string
	promptCaching bool
	effort        Effort // reasoning effort; "" sends no thinking config
	client        *http.Client

	// maxTokensState starts at anthropicDefaultMaxTokens: the Messages
	// API requires max_tokens on every request.
	maxTokensState
}

var _ OutputCapEscalator = (*AnthropicAPI)(nil)

// anthropicProviderName labels errors and [AuthError.Provider].
const anthropicProviderName = "anthropic"

// anthropicVersion is the API version header required by the Anthropic API.
const anthropicVersion = "2023-06-01"

// NewAnthropicAPI creates an AnthropicAPI provider. effort enables
// extended thinking: adaptive at that effort on current models, a mapped
// budget on pre-4.6 ones ("" sends no thinking config).
func NewAnthropicAPI(baseURL, model string, auth Auth, promptCaching bool, effort Effort) *AnthropicAPI {
	return &AnthropicAPI{
		auth:           auth,
		baseURL:        strings.TrimRight(baseURL, "/"),
		model:          model,
		promptCaching:  promptCaching,
		effort:         effort,
		maxTokensState: maxTokensState{maxTokens: anthropicDefaultMaxTokens},
		client:         apiClient(),
	}
}

// AnthropicKeyAuth implements Auth by setting the x-api-key header,
// which is the standard authentication method for the Anthropic API.
type AnthropicKeyAuth string

// Authenticate sets the x-api-key header with the static key.
// Skips the header if the key is empty.
func (k AnthropicKeyAuth) Authenticate(_ context.Context, req *http.Request) error {
	if k != "" {
		req.Header.Set("x-api-key", string(k))
	}
	return nil
}

// --- Anthropic request types ---

// anthropicRequest is the JSON wire format for POST /v1/messages.
type anthropicRequest struct {
	Model        string                 `json:"model"`
	MaxTokens    int                    `json:"max_tokens"`
	System       []anthropicContent     `json:"system,omitempty"`
	Messages     []anthropicMessage     `json:"messages"`
	Tools        []anthropicToolDef     `json:"tools,omitempty"`
	Stream       bool                   `json:"stream"`
	Metadata     *anthropicMetadata     `json:"metadata,omitempty"`
	Thinking     *anthropicThinking     `json:"thinking,omitempty"`
	OutputConfig *anthropicOutputConfig `json:"output_config,omitempty"`
}

// anthropicThinking configures extended thinking: "adaptive" (depth set by
// output_config.effort) on Claude 4.6+, or "enabled" with a fixed budget on
// older models. Current models reject budget_tokens with a 400.
type anthropicThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
	// Display "summarized" streams a summary of the thinking; current
	// models default to "omitted", which streams empty thinking text.
	Display string `json:"display,omitempty"`
}

// anthropicOutputConfig carries the effort level for adaptive thinking.
type anthropicOutputConfig struct {
	Effort string `json:"effort"`
}

// anthropicBudgetModels are the model-ID prefixes that predate adaptive
// thinking (before Claude 4.6) and so take a fixed budget_tokens. Anything
// else, including models newer than this list, gets adaptive thinking.
var anthropicBudgetModels = []string{
	"claude-3",
	"claude-opus-4-0", "claude-opus-4-1", "claude-opus-4-2025", "claude-opus-4-5",
	"claude-sonnet-4-0", "claude-sonnet-4-2025", "claude-sonnet-4-5",
	"claude-haiku-4-5",
}

// anthropicBudgetThinking reports whether model takes budget_tokens.
func anthropicBudgetThinking(model string) bool {
	m := strings.ToLower(model)
	return slices.ContainsFunc(anthropicBudgetModels, func(p string) bool { return strings.HasPrefix(m, p) })
}

// anthropicEffort maps an effort to the API level. Claude 4.6 predates
// xhigh (added with Opus 4.7), so it steps down to high there.
func anthropicEffort(model string, e Effort) string {
	m := strings.ToLower(model)
	if e == EffortXHigh && (strings.HasPrefix(m, "claude-opus-4-6") || strings.HasPrefix(m, "claude-sonnet-4-6")) {
		return string(EffortHigh)
	}
	return string(e)
}

// anthropicThinkingBudget maps an effort level to an extended-thinking
// token budget (also the max_tokens headroom for adaptive thinking).
// Returns 0 for an unset/unrecognized effort, which sends no thinking config.
func anthropicThinkingBudget(e Effort) int {
	switch e {
	case EffortLow:
		return 1024
	case EffortMedium:
		return 4096
	case EffortHigh:
		return 8192
	case EffortXHigh:
		return 16384
	case EffortMax:
		return 24576
	default:
		return 0
	}
}

// anthropicMessage is a single message in the Anthropic format.
type anthropicMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"` // string or []anthropicContent
}

// anthropicContent is a typed content block in the Anthropic format.
type anthropicContent struct {
	Type         string           `json:"type"`
	Text         string           `json:"text,omitempty"`
	ID           string           `json:"id,omitempty"`
	Name         string           `json:"name,omitempty"`
	Input        any              `json:"input,omitempty"`       // json.RawMessage for tool_use
	ToolUseID    string           `json:"tool_use_id,omitempty"` // tool_result only
	Content      any              `json:"content,omitempty"`     // tool_result content (string or []anthropicContent)
	IsError      bool             `json:"is_error,omitempty"`    // tool_result only
	Thinking     *string          `json:"thinking,omitempty"`    // "thinking" block text; non-nil keeps "" (omitted display)
	Signature    string           `json:"signature,omitempty"`   // "thinking" block signature
	Data         string           `json:"data,omitempty"`        // "redacted_thinking" opaque payload
	Source       *anthropicSource `json:"source,omitempty"`      // "image" block
	CacheControl *CacheControl    `json:"cache_control,omitempty"`
}

// anthropicToolDef is the tool definition format for the Anthropic API.
type anthropicToolDef struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	InputSchema  FunctionParams `json:"input_schema"`
	CacheControl *CacheControl  `json:"cache_control,omitempty"`
}

// anthropicMetadata holds optional request metadata.
type anthropicMetadata struct {
	UserID string `json:"user_id,omitempty"`
}

// --- Anthropic SSE response types ---

// anthropicMessageStart is the message_start event payload.
type anthropicMessageStart struct {
	Message struct {
		ID    string          `json:"id"`
		Usage *anthropicUsage `json:"usage"`
	} `json:"message"`
}

// anthropicContentBlockStart is the content_block_start event payload.
type anthropicContentBlockStart struct {
	Index        int `json:"index"`
	ContentBlock struct {
		Type  string          `json:"type"`
		ID    string          `json:"id,omitempty"`
		Name  string          `json:"name,omitempty"`
		Text  string          `json:"text,omitempty"`
		Input json.RawMessage `json:"input,omitempty"`
		// Data is the opaque payload of a redacted_thinking block, which
		// arrives whole on block start (no deltas follow).
		Data string `json:"data,omitempty"`
	} `json:"content_block"`
}

// anthropicContentBlockDelta is the content_block_delta event payload.
type anthropicContentBlockDelta struct {
	Index int `json:"index"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text,omitempty"`
		PartialJSON string `json:"partial_json,omitempty"`
		// Thinking is the delta text for a thinking_delta; Signature is the
		// (single) signature_delta over a completed thinking block.
		Thinking  string `json:"thinking,omitempty"`
		Signature string `json:"signature,omitempty"`
	} `json:"delta"`
}

// anthropicMessageDelta is the message_delta event payload.
type anthropicMessageDelta struct {
	Delta struct {
		StopReason string `json:"stop_reason"`
	} `json:"delta"`
	Usage *anthropicUsage `json:"usage"`
}

// anthropicErrorEvent is the payload of a streamed `event: error`.
type anthropicErrorEvent struct {
	Error *apiError `json:"error"`
}

// anthropicUsage holds token consumption data from the Anthropic API.
type anthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

// --- Message translation ---

// convertAssistantMessage converts an assistant Message with optional tool calls
// into Anthropic content blocks.
func convertAssistantMessage(m Message) anthropicMessage {
	var blocks []anthropicContent
	// Reasoning blocks MUST lead the assistant turn: Anthropic requires the
	// thinking block first and replayed verbatim (with its signature) when
	// the turn is followed by tool results, or the request 400s.
	if m.Reasoning != nil {
		for _, rb := range m.Reasoning.Blocks {
			switch rb.Type {
			case "thinking":
				// Replay verbatim: with display omitted the text is "", and the
				// API still requires the thinking key, so it must not be dropped.
				blocks = append(blocks, anthropicContent{Type: "thinking", Thinking: &rb.Text, Signature: rb.Signature})
			case "redacted_thinking":
				blocks = append(blocks, anthropicContent{Type: "redacted_thinking", Data: rb.Data})
			}
		}
	}
	if m.Content != "" {
		blocks = append(blocks, anthropicContent{Type: "text", Text: m.Content})
	}
	for _, tc := range m.ToolCalls {
		blocks = append(blocks, anthropicContent{
			Type:  "tool_use",
			ID:    tc.ID,
			Name:  tc.Function.Name,
			Input: parseToolInput(tc.Function.Arguments),
		})
	}
	return anthropicMessage{Role: "assistant", Content: blocks}
}

// parseToolInput parses a JSON arguments string into a value suitable for
// the Anthropic tool_use input field.
func parseToolInput(args string) any {
	if args == "" {
		return map[string]any{}
	}
	var input any
	if err := json.Unmarshal([]byte(args), &input); err != nil {
		// Falling back to the raw (invalid-JSON) string would later fail
		// json.Marshal of the WHOLE request, poisoning every subsequent
		// call. Degrade only this one bad input to an empty object.
		slog.Warn("anthropic: unparseable tool arguments, substituting empty object", "err", err)
		return json.RawMessage("{}")
	}
	return input
}

// anthropicSource is where an image block's picture comes from: here
// always the bytes themselves.
type anthropicSource struct {
	Type      string `json:"type"` // "base64"
	MediaType string `json:"media_type"`
	Data      []byte `json:"data"` // base64 in JSON, written straight into the body
}

// anthropicBlocks is a message's text and images as content blocks. The
// text is left out when images stand alone: an empty text block is refused.
func anthropicBlocks(text string, images []Image) []anthropicContent {
	return contentParts(text, images,
		func(t string) anthropicContent { return anthropicContent{Type: "text", Text: t} },
		func(img Image) anthropicContent {
			return anthropicContent{Type: "image", Source: &anthropicSource{Type: "base64", MediaType: img.MediaType, Data: img.Data}}
		})
}

// batchToolResult appends a tool_result block to the message list, batching
// consecutive tool results into a single user message.
func batchToolResult(msgs []anthropicMessage, block anthropicContent) []anthropicMessage {
	if n := len(msgs); n > 0 {
		prev := &msgs[n-1]
		if prev.Role == "user" {
			if blocks, ok := prev.Content.([]anthropicContent); ok && len(blocks) > 0 && blocks[0].Type == "tool_result" {
				prev.Content = append(blocks, block)
				return msgs
			}
		}
	}
	return append(msgs, anthropicMessage{
		Role:    "user",
		Content: []anthropicContent{block},
	})
}

// convertToolDefs converts internal tool definitions to the Anthropic format.
func convertToolDefs(tools []ToolDef, promptCaching bool) []anthropicToolDef {
	result := make([]anthropicToolDef, len(tools))
	for i, t := range tools {
		result[i] = anthropicToolDef{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			InputSchema: t.Function.Parameters,
		}
	}
	if promptCaching && len(result) > 0 {
		result[len(result)-1].CacheControl = ephemeralCache
	}
	return result
}

// buildAnthropicRequest translates the codebase's typed into the Anthropic wire format.
func (a *AnthropicAPI) buildAnthropicRequest(messages []Message, tools []ToolDef) *anthropicRequest {
	var system []anthropicContent
	var anthropicMsgs []anthropicMessage

	for i, m := range messages {
		switch m.Role {
		case "system":
			block := anthropicContent{Type: "text", Text: m.Content}
			if a.promptCaching && i == 0 {
				block.CacheControl = ephemeralCache
			}
			system = append(system, block)
		case "user":
			anthropicMsgs = append(anthropicMsgs, anthropicMessage{
				Role:    "user",
				Content: anthropicBlocks(m.Content, m.Images),
			})
		case "assistant":
			anthropicMsgs = append(anthropicMsgs, convertAssistantMessage(m))
		case "tool":
			// A result with images is a list of blocks; one without stays text.
			var content any = m.Content
			if len(m.Images) > 0 {
				content = anthropicBlocks(m.Content, m.Images)
			}
			anthropicMsgs = batchToolResult(anthropicMsgs, anthropicContent{
				Type:      "tool_result",
				ToolUseID: m.ToolCallID,
				Content:   content,
			})
		}
	}

	// Prompt caching breakpoint: second-to-last message.
	if a.promptCaching && len(anthropicMsgs) >= 3 {
		idx := len(anthropicMsgs) - 2
		msg := &anthropicMsgs[idx]
		if blocks, ok := msg.Content.([]anthropicContent); ok && len(blocks) > 0 {
			blocks[len(blocks)-1].CacheControl = ephemeralCache
			msg.Content = blocks
		}
	}

	maxTokens := a.MaxTokens()

	req := &anthropicRequest{
		Model:     a.model,
		MaxTokens: maxTokens,
		System:    system,
		Messages:  anthropicMsgs,
		Tools:     convertToolDefs(tools, a.promptCaching),
		Stream:    true,
	}
	// Extended thinking when effort is set. max_tokens covers thinking AND
	// output, so the mapped budget goes on top of the output cap either way:
	// as the fixed budget on pre-4.6 models, as headroom for adaptive.
	if budget := anthropicThinkingBudget(a.effort); budget > 0 {
		req.MaxTokens = budget + maxTokens
		if anthropicBudgetThinking(a.model) {
			req.Thinking = &anthropicThinking{Type: "enabled", BudgetTokens: budget}
		} else {
			req.Thinking = &anthropicThinking{Type: "adaptive", Display: "summarized"}
			req.OutputConfig = &anthropicOutputConfig{Effort: anthropicEffort(a.model, a.effort)}
		}
	}
	return req
}

// --- Streaming ---

// Stream sends a chat completion request to the Anthropic Messages API
// and returns a channel of streaming events.
func (a *AnthropicAPI) Stream(ctx context.Context, messages []Message, tools []ToolDef) (<-chan StreamEvent, error) {
	apiReq := a.buildAnthropicRequest(messages, tools)
	body, err := json.Marshal(apiReq)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", a.baseURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", anthropicVersion)
	if err := a.auth.Authenticate(ctx, req); err != nil {
		return nil, fmt.Errorf("authenticate: %w", err)
	}

	resp, err := openStream(a.client, req, anthropicProviderName, a.auth)
	if err != nil {
		return nil, err
	}
	return startSSEReader(ctx, resp, a.readAnthropicSSE), nil
}

// anthropicBlockState tracks the state of an in-progress content block.
type anthropicBlockState struct {
	blockType string // "text", "tool_use", "thinking", or "redacted_thinking"
	toolID    string
	toolName  string
	args      strings.Builder
	// thinking accumulates a thinking block's text; signature is its
	// verbatim signature; data is a redacted_thinking block's opaque payload.
	thinking  strings.Builder
	signature string
	data      string
}

// anthropicStreamState accumulates state across the SSE stream.
type anthropicStreamState struct {
	usage      *Usage
	blocks     map[int]*anthropicBlockState
	inputUsage *anthropicUsage
	// truncated is set when the Anthropic message_delta reports
	// stop_reason="max_tokens", i.e., the model hit the output cap.
	truncated bool
	// thought is set once thinking has streamed, from block thoughtIn: a
	// later block's thinking opens with a break, or the two run together.
	thought   bool
	thoughtIn int
}

// handleBlockStart processes a content_block_start event. A non-nil error
// is terminal — the caller ends the stream with it; nil continues. A
// malformed block_start is tolerated (logged, nil) since it carries no
// state we depend on.
func (s *anthropicStreamState) handleBlockStart(data string) error {
	var evt anthropicContentBlockStart
	if err := json.Unmarshal([]byte(data), &evt); err != nil {
		slog.Warn("anthropic: unmarshal content_block_start", "err", err, "data", data[:min(len(data), 200)])
		return nil
	}
	if evt.Index < 0 || evt.Index >= maxToolCalls {
		return fmt.Errorf("content block index out of bounds (max %d)", maxToolCalls)
	}
	// A redacted_thinking payload arrives whole here; bound it like the
	// streamed text path so an oversized block cannot be persisted and
	// replayed.
	if len(evt.ContentBlock.Data) > maxThinkingBytes {
		return fmt.Errorf("redacted thinking exceeded %d bytes", maxThinkingBytes)
	}
	s.blocks[evt.Index] = &anthropicBlockState{
		blockType: evt.ContentBlock.Type,
		toolID:    evt.ContentBlock.ID,
		toolName:  evt.ContentBlock.Name,
		data:      evt.ContentBlock.Data, // redacted_thinking payload (whole on start)
	}
	return nil
}

// handleBlockDelta processes a content_block_delta event. It returns the
// event to stream for a text or thinking delta, else nil, and a non-nil
// error when a size limit is exceeded — the caller ends the stream with it.
func (s *anthropicStreamState) handleBlockDelta(data string) (*StreamEvent, error) {
	var evt anthropicContentBlockDelta
	if err := json.Unmarshal([]byte(data), &evt); err != nil {
		slog.Warn("anthropic: unmarshal content_block_delta", "err", err, "data", data[:min(len(data), 200)])
		return nil, nil
	}
	block, ok := s.blocks[evt.Index]
	if !ok {
		slog.Warn("anthropic: delta for unknown block", "index", evt.Index)
		return nil, nil
	}
	switch evt.Delta.Type {
	case "text_delta":
		if evt.Delta.Text != "" {
			return &StreamEvent{Token: evt.Delta.Text}, nil
		}
	case "input_json_delta":
		if block.args.Len()+len(evt.Delta.PartialJSON) > maxToolArgBytes {
			return nil, fmt.Errorf("tool arguments exceeded %d bytes", maxToolArgBytes)
		}
		block.args.WriteString(evt.Delta.PartialJSON)
	case "thinking_delta":
		// Kept for replay and shown apart from the answer. Overflow aborts: a
		// truncated text would no longer match its signature, and the next
		// turn would 400.
		if block.thinking.Len()+len(evt.Delta.Thinking) > maxThinkingBytes {
			return nil, fmt.Errorf("thinking exceeded %d bytes", maxThinkingBytes)
		}
		block.thinking.WriteString(evt.Delta.Thinking)
		if evt.Delta.Thinking == "" {
			break
		}
		text := evt.Delta.Thinking
		if s.thought && s.thoughtIn != evt.Index {
			text = "\n\n" + text
		}
		s.thought, s.thoughtIn = true, evt.Index
		return &StreamEvent{Thinking: text}, nil
	case "signature_delta":
		// The signature must be preserved verbatim for replay.
		block.signature += evt.Delta.Signature
	}
	return nil, nil
}

// handleMessageDelta processes a message_delta event.
func (s *anthropicStreamState) handleMessageDelta(data string) {
	var evt anthropicMessageDelta
	if err := json.Unmarshal([]byte(data), &evt); err != nil {
		slog.Warn("anthropic: unmarshal message_delta", "err", err, "data", data[:min(len(data), 200)])
		return
	}
	s.usage = mergeAnthropicUsage(s.inputUsage, evt.Usage)
	if evt.Delta.StopReason == "max_tokens" {
		slog.Warn("anthropic: output truncated (stop_reason=max_tokens)")
		s.truncated = true
	}
}

// finalEvent builds the terminal StreamEvent from accumulated state.
func (s *anthropicStreamState) finalEvent() StreamEvent {
	return StreamEvent{
		Done:      true,
		ToolCalls: finalizeAnthropicBlocks(s.blocks),
		Reasoning: finalizeReasoning(s.blocks),
		Usage:     s.usage,
		Truncated: s.truncated,
	}
}

// dispatchEvent processes a single SSE event, sending text tokens and the
// final event to ch. Returns stop once the stream is complete or ctx is
// cancelled, or a terminal error for [scanSSE] to surface.
func (s *anthropicStreamState) dispatchEvent(ctx context.Context, eventType, data string, ch chan<- StreamEvent) (stop bool, err error) {
	switch eventType {
	case "message_start":
		var evt anthropicMessageStart
		if err := json.Unmarshal([]byte(data), &evt); err != nil {
			slog.Warn("anthropic: unmarshal message_start", "err", err, "data", data[:min(len(data), 200)])
			return false, nil
		}
		s.inputUsage = evt.Message.Usage
	case "content_block_start":
		// Terminal errors: index out of bounds, oversized redacted block.
		return false, s.handleBlockStart(data)
	case "content_block_delta":
		// Terminal on tool-arg or thinking-text overflow, rather than
		// persist a signature-mismatched trace that 400s on the next turn.
		ev, err := s.handleBlockDelta(data)
		if err != nil || ev == nil {
			return false, err
		}
		return !trySend(ctx, ch, *ev), nil
	case "message_delta":
		s.handleMessageDelta(data)
	case "message_stop":
		trySend(ctx, ch, s.finalEvent())
		return true, nil
	case "error":
		var evt anthropicErrorEvent
		if err := json.Unmarshal([]byte(data), &evt); err != nil || evt.Error == nil {
			return false, &StreamError{Detail: oneLine(data)} // unparseable: bounded raw snippet
		}
		return false, evt.Error.streamError()
	}
	return false, nil
}

// readAnthropicSSE dispatches Anthropic SSE events through [scanSSE].
// message_stop emits the final event; clean EOF without one falls back to
// the same accumulated state.
func (a *AnthropicAPI) readAnthropicSSE(ctx context.Context, body io.ReadCloser, ch chan<- StreamEvent) {
	state := &anthropicStreamState{blocks: make(map[int]*anthropicBlockState)}
	scanSSE(ctx, body, ch, anthropicProviderName, func(eventType, data string) (bool, error) {
		return state.dispatchEvent(ctx, eventType, data, ch)
	}, state.finalEvent)
}

// mergeAnthropicUsage combines input usage (from message_start) with output
// usage (from message_delta) into the internal Usage type.
func mergeAnthropicUsage(input, output *anthropicUsage) *Usage {
	u := &Usage{}
	if input != nil {
		u.PromptTokens = input.InputTokens
		u.CachedTokens = input.CacheReadInputTokens
		u.CacheWriteTokens = input.CacheCreationInputTokens
	}
	if output != nil {
		u.CompletionTokens = output.OutputTokens
		// Output usage also reports cache tokens — prefer the latest.
		if output.CacheReadInputTokens > 0 {
			u.CachedTokens = output.CacheReadInputTokens
		}
		if output.CacheCreationInputTokens > 0 {
			u.CacheWriteTokens = output.CacheCreationInputTokens
		}
	}
	return u
}

// finalizeAnthropicBlocks extracts completed tool calls from the block state.
func finalizeAnthropicBlocks(blocks map[int]*anthropicBlockState) []ToolCall {
	// Sorted keys for deterministic output with sparse indices.
	var calls []ToolCall
	for _, i := range slices.Sorted(maps.Keys(blocks)) {
		block := blocks[i]
		if block.blockType != "tool_use" {
			continue
		}
		calls = append(calls, ToolCall{
			ID:   block.toolID,
			Type: "function",
			Function: FunctionCall{
				Name:      block.toolName,
				Arguments: block.args.String(),
			},
		})
	}
	return calls
}

// finalizeReasoning collects the thinking / redacted_thinking blocks into
// a reasoning trace, preserving their order (block index) so replay is
// faithful. Returns nil when the response contained no reasoning, keeping
// the common (non-thinking) path's StreamEvent.Reasoning nil.
func finalizeReasoning(blocks map[int]*anthropicBlockState) *ReasoningTrace {
	var out []ReasoningBlock
	for _, i := range slices.Sorted(maps.Keys(blocks)) {
		b := blocks[i]
		switch b.blockType {
		case "thinking":
			out = append(out, ReasoningBlock{
				Type:      "thinking",
				Text:      b.thinking.String(),
				Signature: b.signature,
			})
		case "redacted_thinking":
			out = append(out, ReasoningBlock{Type: "redacted_thinking", Data: b.data})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return &ReasoningTrace{Blocks: out}
}

// anthropicModelsResponse is the JSON response from GET /v1/models.
type anthropicModelsResponse struct {
	Data []struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
	} `json:"data"`
}

// ListModels queries the Anthropic /v1/models endpoint.
// This validates auth and returns available models.
func (a *AnthropicAPI) ListModels(ctx context.Context) ([]ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/v1/models", nil)
	if err != nil {
		return nil, fmt.Errorf("llm: create request: %w", err)
	}
	req.Header.Set("anthropic-version", anthropicVersion)
	if err := a.auth.Authenticate(ctx, req); err != nil {
		return nil, fmt.Errorf("llm: authenticate: %w", err)
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("llm: list models: %w", err)
	}
	defer func() { _ = resp.Body.Close() }() // HTTP response body close rarely fails

	if resp.StatusCode != http.StatusOK {
		_, _ = io.ReadAll(io.LimitReader(resp.Body, 1024)) // drain body for connection reuse; content not needed
		return nil, fmt.Errorf("llm: list models: HTTP %d", resp.StatusCode)
	}

	var result anthropicModelsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("llm: decode models response: %w", err)
	}

	models := make([]ModelInfo, len(result.Data))
	for i, m := range result.Data {
		name := m.DisplayName
		if name == "" {
			name = m.ID
		}
		models[i] = ModelInfo{ID: m.ID, Name: name}
	}
	return models, nil
}
