package llm

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// AgentAPI implements Provider using an OpenAI-compatible chat completions API.
type AgentAPI struct {
	auth          Auth
	baseURL       string
	model         string
	promptCaching bool
	effort        Effort // reasoning effort; "" omits reasoning_effort
	client        *http.Client

	// maxTokensState's zero value omits max_tokens so the provider
	// default applies until the agent escalates.
	maxTokensState
}

var _ OutputCapEscalator = (*AgentAPI)(nil)

// agentAPIProviderName labels errors and [AuthError.Provider] for the
// generic OpenAI-compatible adapter (OpenRouter, OpenAI, local servers).
const agentAPIProviderName = "openai-compat"

// NewAgentAPI creates an AgentAPI provider with the given base URL, model,
// authenticator, prompt caching flag, and reasoning effort. When promptCaching
// is true, messages are annotated with cache_control breakpoints for
// Anthropic-style prompt caching. effort "" omits the reasoning_effort field.
func NewAgentAPI(baseURL, model string, auth Auth, promptCaching bool, effort Effort) *AgentAPI {
	return &AgentAPI{
		auth:          auth,
		baseURL:       strings.TrimRight(baseURL, "/"),
		model:         model,
		promptCaching: promptCaching,
		effort:        effort,
		client:        apiClient(),
	}
}

// apiClient is the client a provider sends its credentials with. It has
// no overall timeout, which would cut a stream, and follows a redirect
// only within the endpoint's origin: a key or a replayed body stays there.
func apiClient() *http.Client {
	return &http.Client{Transport: agentTransport(), CheckRedirect: sameOrigin}
}

// maxRedirects is how many redirects a request may follow, as net/http does.
const maxRedirects = 10

// sameOrigin refuses a redirect to another scheme or host.
func sameOrigin(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	from := via[0].URL
	if req.URL.Scheme != from.Scheme || !strings.EqualFold(req.URL.Host, from.Host) {
		return fmt.Errorf("refusing a redirect from %s://%s to %s://%s: credentials stay with the endpoint",
			from.Scheme, from.Host, req.URL.Scheme, req.URL.Host)
	}
	return nil
}

// agentTransport clones http.DefaultTransport and adds connection timeouts.
// Preserves proxy support, keep-alive, and other defaults where possible.
func agentTransport() *http.Transport {
	if dt, ok := http.DefaultTransport.(*http.Transport); ok && dt != nil {
		t := dt.Clone()
		t.ResponseHeaderTimeout = 30 * time.Second
		return t
	}
	return &http.Transport{
		ResponseHeaderTimeout: 30 * time.Second,
	}
}

// streamOptions requests usage data in streaming responses.
type streamOptions struct {
	// IncludeUsage asks the provider to include token counts on the final chunk.
	IncludeUsage bool `json:"include_usage"`
}

// includeUsage is the shared stream_options value — always request usage data.
var includeUsage = &streamOptions{IncludeUsage: true}

type chatRequest struct {
	Model         string         `json:"model"`
	Messages      any            `json:"messages"` // []Message, or []cachingMessage when one carries images
	Stream        bool           `json:"stream"`
	Store         bool           `json:"store"`
	Tools         []ToolDef      `json:"tools,omitempty"`
	StreamOptions *streamOptions `json:"stream_options,omitempty"`
	// MaxTokens caps the completion length. Omitted (0) means "use the
	// provider's default"; set after a truncated turn so the retry has
	// more headroom. Uses omitempty so we only start sending the field
	// once escalation has happened.
	MaxTokens int `json:"max_tokens,omitempty"`
	// ReasoningEffort selects a reasoning model's effort (low|medium|high).
	// Omitted when empty so non-reasoning models are unaffected.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// cachingChatRequest is the JSON wire format when prompt caching is enabled.
// Messages and tools use extended types that support cache_control annotations.
type cachingChatRequest struct {
	Model           string           `json:"model"`
	Messages        []cachingMessage `json:"messages"`
	Stream          bool             `json:"stream"`
	Store           bool             `json:"store"`
	Tools           []cachingToolDef `json:"tools,omitempty"`
	StreamOptions   *streamOptions   `json:"stream_options,omitempty"`
	MaxTokens       int              `json:"max_tokens,omitempty"`
	ReasoningEffort string           `json:"reasoning_effort,omitempty"`
}

// cachingMessage extends Message with support for content blocks.
// When CacheControl is set, Content is serialized as []contentBlock
// instead of a plain string so the cache_control field can be attached.
type cachingMessage struct {
	Role       string     `json:"role"`
	Content    any        `json:"content,omitempty"` // string or []contentBlock; nil omits the field
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// contentBlock is a typed content element with optional cache control.
type contentBlock struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *CacheControl `json:"cache_control,omitempty"`
}

// chatImagePart is an image in a user message's content, as a data: URL.
type chatImagePart struct {
	Type     string       `json:"type"` // "image_url"
	ImageURL chatImageURL `json:"image_url"`
}

// chatImageURL holds the URL of a [chatImagePart].
type chatImageURL struct {
	URL string `json:"url"`
}

// chatMessages converts messages to the form that can hold content
// parts: a string for text alone, text and image parts for a message
// with images.
func chatMessages(messages []Message) []cachingMessage {
	cms := make([]cachingMessage, len(messages))
	for i, m := range messages {
		// Empty content is nil so omitempty drops the field, as Message's tag
		// does; a tool message must have it, even empty (an image-only result).
		var content any
		if m.Content != "" || m.Role == "tool" {
			content = m.Content
		}
		if len(m.Images) > 0 {
			content = contentParts(m.Content, m.Images,
				func(t string) any { return contentBlock{Type: "text", Text: t} },
				func(img Image) any {
					return chatImagePart{Type: "image_url", ImageURL: chatImageURL{URL: img.dataURL()}}
				})
		}
		cms[i] = cachingMessage{Role: m.Role, Content: content, ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID}
	}
	return cms
}

// cachingToolDef extends ToolDef with optional cache control.
type cachingToolDef struct {
	Type         string        `json:"type"`
	Function     FunctionDef   `json:"function"`
	CacheControl *CacheControl `json:"cache_control,omitempty"`
}

// ephemeralCache is the standard Anthropic cache control value.
var ephemeralCache = &CacheControl{Type: "ephemeral"}

// annotateCacheBreakpoints transforms messages and tools for Anthropic-style
// prompt caching. Places cache_control breakpoints on:
//  1. The system message (static across turns)
//  2. The last tool definition (static within a mode)
//  3. The second-to-last message (caches the growing conversation prefix)
func annotateCacheBreakpoints(messages []Message, tools []ToolDef) ([]cachingMessage, []cachingToolDef) {
	cms := chatMessages(messages)

	// Breakpoint 1: system message → content blocks with cache_control.
	if len(cms) > 0 && cms[0].Role == "system" {
		if s, ok := cms[0].Content.(string); ok && s != "" {
			cms[0].Content = []contentBlock{{
				Type:         "text",
				Text:         s,
				CacheControl: ephemeralCache,
			}}
		}
	}

	// Breakpoint 3: second-to-last message (caches conversation prefix).
	// The last message is the new content; everything before it is stable.
	if len(cms) >= 3 {
		idx := len(cms) - 2
		if s, ok := cms[idx].Content.(string); ok && s != "" {
			cms[idx].Content = []contentBlock{{
				Type:         "text",
				Text:         s,
				CacheControl: ephemeralCache,
			}}
		}
	}

	// Breakpoint 2: last tool definition.
	cts := make([]cachingToolDef, len(tools))
	for i, t := range tools {
		cts[i] = cachingToolDef{
			Type:     t.Type,
			Function: t.Function,
		}
	}
	if len(cts) > 0 {
		cts[len(cts)-1].CacheControl = ephemeralCache
	}

	return cms, cts
}

type sseChunk struct {
	Choices []struct {
		Delta struct {
			Content   string         `json:"content"`
			ToolCalls []sseDeltaCall `json:"tool_calls"`
			// The reasoning some providers stream: DeepSeek, and relays such as
			// OpenRouter, each under its own name.
			ReasoningContent looseText `json:"reasoning_content"`
			Reasoning        looseText `json:"reasoning"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *sseUsage `json:"usage,omitempty"`
	// Error is a failure streamed inside an HTTP-200 response (OpenAI,
	// OpenRouter); it ends the stream.
	Error *apiError `json:"error,omitempty"`
}

// looseText is a string field that providers do not agree on the shape
// of: anything but a string is left empty rather than failing the chunk
// that carries it, with its answer text and tool calls.
type looseText string

// UnmarshalJSON implements [json.Unmarshaler].
func (t *looseText) UnmarshalJSON(data []byte) error {
	var s string
	if json.Unmarshal(data, &s) == nil {
		*t = looseText(s)
	}
	return nil
}

// sseUsage is the token consumption data from the provider.
type sseUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	PromptDetails    *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
}

// sseDeltaCall is a partial tool call from an SSE delta.
// On the first chunk for a tool call, ID and Function.Name are set.
// On subsequent chunks, only Function.Arguments is appended.
type sseDeltaCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

// Stream sends a chat completion request to the OpenAI-compatible endpoint
// and returns a channel of streaming events.
func (a *AgentAPI) Stream(ctx context.Context, messages []Message, tools []ToolDef) (<-chan StreamEvent, error) {
	var body []byte
	var err error

	maxTokens := a.MaxTokens()
	effort := openAIEffort(a.effort)
	// A tool message is text here: a tool result's images follow in a user message.
	messages = hoistToolImages(messages)

	if a.promptCaching {
		cms, cts := annotateCacheBreakpoints(messages, tools)
		body, err = json.Marshal(cachingChatRequest{
			Model:           a.model,
			Messages:        cms,
			Stream:          true,
			Tools:           cts,
			StreamOptions:   includeUsage,
			MaxTokens:       maxTokens,
			ReasoningEffort: effort,
		})
	} else {
		var wire any = messages
		if hasImages(messages) {
			wire = chatMessages(messages)
		}
		body, err = json.Marshal(chatRequest{
			Model:           a.model,
			Messages:        wire,
			Stream:          true,
			Tools:           tools,
			StreamOptions:   includeUsage,
			MaxTokens:       maxTokens,
			ReasoningEffort: effort,
		})
	}
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", a.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if err := a.auth.Authenticate(ctx, req); err != nil {
		return nil, fmt.Errorf("authenticate: %w", err)
	}

	resp, err := openStream(a.client, req, agentAPIProviderName, a.auth)
	if err != nil {
		return nil, err
	}
	return startSSEReader(ctx, resp, a.readSSE), nil
}

// toolCallAccumulator accumulates streamed tool call deltas.
// Uses []*strings.Builder (not []strings.Builder) because strings.Builder
// must not be copied after first use, and slice append can reallocate.
type toolCallAccumulator struct {
	calls []ToolCall
	args  []*strings.Builder
}

// merge returns false if a tool argument exceeds maxToolArgBytes or
// the index is out of bounds.
func (tc *toolCallAccumulator) merge(deltas []sseDeltaCall) bool {
	for _, d := range deltas {
		if d.Index < 0 || d.Index >= maxToolCalls {
			slog.Warn("SSE tool call index out of bounds", "index", d.Index, "max", maxToolCalls)
			return false
		}
		// Grow slices if needed
		for d.Index >= len(tc.calls) {
			tc.calls = append(tc.calls, ToolCall{})
			tc.args = append(tc.args, &strings.Builder{})
		}
		if d.ID != "" {
			tc.calls[d.Index].ID = d.ID
		}
		if d.Type != "" {
			tc.calls[d.Index].Type = d.Type
		}
		if d.Function.Name != "" {
			tc.calls[d.Index].Function.Name = d.Function.Name
		}
		if d.Function.Arguments != "" {
			if tc.args[d.Index].Len()+len(d.Function.Arguments) > maxToolArgBytes {
				slog.Warn("SSE tool args exceeded limit", "index", d.Index, "limit", maxToolArgBytes)
				return false
			}
			tc.args[d.Index].WriteString(d.Function.Arguments)
		}
	}
	return true
}

func (tc *toolCallAccumulator) finalize() []ToolCall {
	for i := range tc.calls {
		tc.calls[i].Function.Arguments = tc.args[i].String()
	}
	return tc.calls
}

// parseUsage converts provider-reported usage into our Usage type.
// Returns nil when the provider didn't report usage.
func parseUsage(u *sseUsage) *Usage {
	if u == nil {
		return nil
	}
	usage := &Usage{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
	}
	if u.PromptDetails != nil {
		// prompt_tokens is the gross input and cached_tokens a subset of
		// it. Split them so PromptTokens is fresh input, as [Usage] promises.
		cached := u.PromptDetails.CachedTokens
		if cached > usage.PromptTokens {
			slog.Warn("openai: cached_tokens > prompt_tokens — clamping",
				"prompt_tokens", usage.PromptTokens, "cached_tokens", cached)
			cached = 0
		}
		usage.PromptTokens -= cached
		usage.CachedTokens = cached
	}
	return usage
}

// sseStreamState accumulates state across OpenAI-compatible SSE chunks.
type sseStreamState struct {
	tc    toolCallAccumulator
	usage *Usage
	// truncated is set when a choice reports finish_reason="length",
	// i.e. the model hit the output cap. Recorded on the finish_reason
	// chunk and surfaced on the terminal event built at [DONE]/EOF.
	truncated bool
}

// terminalEvent builds the Done event emitted from the [DONE]/EOF path in
// readSSE. The terminal event is deferred to that path (not emitted on the
// finish_reason chunk) because OpenAI's stream_options.include_usage sends
// usage in a SEPARATE trailing chunk (choices:[]) AFTER the finish_reason
// chunk; emitting Done early would drop that usage. parseUsage runs on every
// chunk, so providers that instead bundle usage into the finish_reason chunk
// still have it captured here.
func (s *sseStreamState) terminalEvent() StreamEvent {
	return StreamEvent{
		Done:      true,
		ToolCalls: s.tc.finalize(),
		Usage:     s.usage,
		Truncated: s.truncated,
	}
}

// handleChunk processes one SSE data line. Returns stop when the consumer
// is gone, or a terminal error (streamed provider error, payload-limit
// breach) for [scanSSE] to surface instead of a silent close.
func (s *sseStreamState) handleChunk(ctx context.Context, data string, ch chan<- StreamEvent) (stop bool, err error) {
	var chunk sseChunk
	if err := json.Unmarshal([]byte(data), &chunk); err != nil {
		slog.Warn("SSE unmarshal error", "err", err, "data", data[:min(len(data), 200)])
		return false, nil
	}

	if chunk.Error != nil {
		return false, chunk.Error.streamError()
	}
	if parsed := parseUsage(chunk.Usage); parsed != nil {
		s.usage = parsed
	}
	if len(chunk.Choices) == 0 {
		return false, nil
	}

	choice := chunk.Choices[0]
	thinking := string(cmp.Or(choice.Delta.ReasoningContent, choice.Delta.Reasoning))
	if delta := choice.Delta.Content; delta != "" || thinking != "" {
		if !trySend(ctx, ch, StreamEvent{Token: delta, Thinking: thinking}) {
			return true, nil
		}
	}
	if len(choice.Delta.ToolCalls) > 0 && !s.tc.merge(choice.Delta.ToolCalls) {
		return false, fmt.Errorf("tool call stream exceeded limits (max %d calls, %d arg bytes)", maxToolCalls, maxToolArgBytes)
	}
	if choice.FinishReason != nil && *choice.FinishReason == "length" {
		s.truncated = true
		slog.Warn("openai-compat: output truncated (finish_reason=length)")
	}
	// Never emit Done on the finish_reason chunk: usage arrives in a
	// separate trailing chunk. The terminal event is built from the
	// [DONE]/EOF path once that chunk (if any) is consumed.
	return false, nil
}

// readSSE dispatches OpenAI-compatible SSE data lines through [scanSSE].
// "[DONE]" and clean EOF both emit the terminal event built from the
// accumulated state (finish_reason and/or usage captured on the way).
func (a *AgentAPI) readSSE(ctx context.Context, body io.ReadCloser, ch chan<- StreamEvent) {
	var state sseStreamState
	scanSSE(ctx, body, ch, agentAPIProviderName, func(_, data string) (bool, error) {
		return state.handleChunk(ctx, data, ch)
	}, state.terminalEvent)
}
