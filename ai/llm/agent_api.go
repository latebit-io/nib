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

	// maxTokensState's zero value omits max_tokens from requests.
	maxTokensState
}

var _ OutputCapEscalator = (*AgentAPI)(nil)

// agentAPIProviderName labels the OpenAI-compatible adapter's errors and [AuthError.Provider].
const agentAPIProviderName = "openai-compat"

// NewAgentAPI creates an AgentAPI provider for an OpenAI-compatible endpoint.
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

// apiClient returns a timeout-free client following only same-origin redirects.
func apiClient() *http.Client {
	return &http.Client{Transport: agentTransport(), CheckRedirect: sameOrigin}
}

// maxRedirects is how many redirects a request may follow.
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
	// IncludeUsage requests token counts on the final chunk.
	IncludeUsage bool `json:"include_usage"`
}

// includeUsage is the shared stream_options value requesting usage data.
var includeUsage = &streamOptions{IncludeUsage: true}

type chatRequest struct {
	Model         string         `json:"model"`
	Messages      any            `json:"messages"` // []Message, or []cachingMessage when one carries images
	Stream        bool           `json:"stream"`
	Store         bool           `json:"store"`
	Tools         []ToolDef      `json:"tools,omitempty"`
	StreamOptions *streamOptions `json:"stream_options,omitempty"`
	// MaxTokens caps the completion length; 0 omits the field.
	MaxTokens int `json:"max_tokens,omitempty"`
	// ReasoningEffort selects a reasoning model's effort; omitted when empty.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// cachingChatRequest is the request wire format under prompt caching.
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

// chatImagePart is a user-message image as a data: URL.
type chatImagePart struct {
	Type     string       `json:"type"` // "image_url"
	ImageURL chatImageURL `json:"image_url"`
}

// chatImageURL holds the URL of a [chatImagePart].
type chatImageURL struct {
	URL string `json:"url"`
}

// chatMessages converts messages to the form holding content parts.
func chatMessages(messages []Message) []cachingMessage {
	cms := make([]cachingMessage, len(messages))
	for i, m := range messages {
		// Empty content is dropped, except on a tool message.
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

// annotateCacheBreakpoints places cache_control breakpoints on messages and tools.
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

	// Breakpoint 3: the second-to-last message, caching the conversation prefix.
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
			// ReasoningContent and Reasoning carry the reasoning some providers stream.
			ReasoningContent looseText `json:"reasoning_content"`
			Reasoning        looseText `json:"reasoning"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *sseUsage `json:"usage,omitempty"`
	// Error is an in-stream failure; it ends the stream.
	Error *apiError `json:"error,omitempty"`
}

// looseText is a string that decodes non-strings as empty.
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

// sseDeltaCall is one SSE delta's partial tool call.
type sseDeltaCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

// Stream sends a chat completion request; returns streaming events.
func (a *AgentAPI) Stream(ctx context.Context, messages []Message, tools []ToolDef) (<-chan StreamEvent, error) {
	var body []byte
	var err error

	maxTokens := a.MaxTokens()
	effort := openAIEffort(a.effort)
	// A tool result's images follow in a user message.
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
type toolCallAccumulator struct {
	calls []ToolCall
	args  []*strings.Builder
}

// merge accumulates deltas; false past maxToolArgBytes or index bounds.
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

// parseUsage converts provider-reported usage to Usage; nil when unreported.
func parseUsage(u *sseUsage) *Usage {
	if u == nil {
		return nil
	}
	usage := &Usage{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
	}
	if u.PromptDetails != nil {
		// PromptTokens is prompt_tokens minus its cached_tokens subset.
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
	// truncated is set when a choice reports finish_reason="length".
	truncated bool
}

// terminalEvent builds the Done event readSSE emits at [DONE]/EOF.
func (s *sseStreamState) terminalEvent() StreamEvent {
	return StreamEvent{
		Done:      true,
		ToolCalls: s.tc.finalize(),
		Usage:     s.usage,
		Truncated: s.truncated,
	}
}

// handleChunk processes one SSE line; stop means consumer gone.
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
	// Done is built at [DONE]/EOF, not on finish_reason.
	return false, nil
}

// readSSE dispatches OpenAI-compatible SSE data lines through [scanSSE].
func (a *AgentAPI) readSSE(ctx context.Context, body io.ReadCloser, ch chan<- StreamEvent) {
	var state sseStreamState
	scanSSE(ctx, body, ch, agentAPIProviderName, func(_, data string) (bool, error) {
		return state.handleChunk(ctx, data, ch)
	}, state.terminalEvent)
}
