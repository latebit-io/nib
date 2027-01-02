package llm

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Message represents a single message in a conversation.
type Message struct {
	// Role is the message role: "system", "user", "assistant", or "tool".
	Role string `json:"role"`
	// Content is the text content of the message.
	Content string `json:"content,omitempty"`
	// ToolCalls are the tool calls an assistant message requests.
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ToolCallID names the tool call a tool-role message answers.
	ToolCallID string `json:"tool_call_id,omitempty"`
	// Reasoning is the assistant turn's provider reasoning trace.
	Reasoning *ReasoningTrace `json:"reasoning,omitempty"`
	// Images are pictures the message carries for the model.
	Images []Image `json:"-"`
}

// ReasoningTrace is an assistant turn's reasoning, as ordered blocks.
type ReasoningTrace struct {
	// Blocks are the reasoning blocks in the model's order.
	Blocks []ReasoningBlock
}

// ReasoningBlock is one block of a [ReasoningTrace].
type ReasoningBlock struct {
	// Type is the block kind: "thinking" or "redacted_thinking".
	Type string
	// Text is the visible reasoning text for a "thinking" block.
	Text string
	// Signature is the provider's signature over a "thinking" block.
	Signature string
	// Data is the opaque payload of a "redacted_thinking" block.
	Data string
}

// ToolCall represents a function call the LLM wants to make.
type ToolCall struct {
	// ID is the unique identifier for this tool call.
	ID string `json:"id"`
	// Type is the tool call type (always "function").
	Type string `json:"type"`
	// Function contains the function name and arguments.
	Function FunctionCall `json:"function"`
}

// FunctionCall is the name and arguments of a tool call.
type FunctionCall struct {
	// Name is the function name to call.
	Name string `json:"name"`
	// Arguments is the raw JSON string of function arguments.
	Arguments string `json:"arguments"`
}

// Usage holds one LLM call's token counts.
type Usage struct {
	// PromptTokens is the number of fresh (uncached) input tokens.
	PromptTokens int
	// CompletionTokens is the number of output tokens generated.
	CompletionTokens int
	// CachedTokens counts the input tokens served from cache.
	CachedTokens int
	// CacheWriteTokens counts input tokens written to the prompt cache.
	CacheWriteTokens int
}

// StreamEvent is one chunk from the LLM stream.
type StreamEvent struct {
	// Token is the text delta.
	Token string
	// Thinking is a delta of the model's reasoning.
	Thinking string
	// ToolCalls are the accumulated tool calls.
	ToolCalls []ToolCall
	// Reasoning is the assistant turn's reasoning trace.
	Reasoning *ReasoningTrace
	// Done is true when the stream is complete.
	Done bool
	// Usage holds the call's token counts.
	Usage *Usage
	// Truncated reports generation stopped at the output token limit.
	Truncated bool
	// Err is a provider-side stream failure, ending the stream.
	Err error
}

// CacheControl marks messages and tool definitions for prompt caching.
type CacheControl struct {
	// Type is the cache control type (always "ephemeral").
	Type string `json:"type"`
}

// sseMaxLineBytes caps a single SSE line.
const sseMaxLineBytes = 10 * 1024 * 1024

// maxToolArgBytes caps the total size of streamed tool-call arguments.
const maxToolArgBytes = sseMaxLineBytes

// maxToolCalls caps the tool calls in a single response.
const maxToolCalls = 128

// maxThinkingBytes caps a captured extended-thinking block.
const maxThinkingBytes = 2 * 1024 * 1024

// sseIdleTimeout caps the wait between consecutive SSE chunks.
var sseIdleTimeout = 60 * time.Second

// streamWatchdog closes a response body idle for sseIdleTimeout.
type streamWatchdog struct {
	timer   *time.Timer
	stalled atomic.Bool
}

// newStreamWatchdog starts body's idle watchdog; the caller stops it.
func newStreamWatchdog(body io.Closer) *streamWatchdog {
	w := &streamWatchdog{}
	w.timer = time.AfterFunc(sseIdleTimeout, func() {
		w.stalled.Store(true)
		_ = body.Close() // close error dropped
	})
	return w
}

// reset restarts the idle countdown unless the watchdog fired.
func (w *streamWatchdog) reset() {
	if w.stalled.Load() {
		return
	}
	w.timer.Reset(sseIdleTimeout)
}

// stop halts the watchdog, also after it has fired.
func (w *streamWatchdog) stop() { w.timer.Stop() }

// fired reports whether the watchdog closed the body.
func (w *streamWatchdog) fired() bool { return w.stalled.Load() }

// errStreamStalled is the terminal error of a stalled stream.
var errStreamStalled = fmt.Errorf("llm: stream stalled (no data for %s)", sseIdleTimeout)

// trySend sends evt on ch; false once ctx ends.
func trySend(ctx context.Context, ch chan<- StreamEvent, evt StreamEvent) bool {
	select {
	case ch <- evt:
		return true
	case <-ctx.Done():
		return false
	}
}

// openStream returns req's response when its status is 200.
func openStream(client *http.Client, req *http.Request, provider string, auth Auth) (*http.Response, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, keysOf(req).hide(fmt.Errorf("%s: http request: %w", provider, err))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, keysOf(req).hide(handleErrorStatus(provider, auth, resp))
	}
	return resp, nil
}

// handleErrorStatus turns a non-200 response into a typed error.
func handleErrorStatus(provider string, auth Auth, resp *http.Response) error {
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2048))
	_ = resp.Body.Close() // close error dropped
	if resp.StatusCode == http.StatusUnauthorized {
		if readErr != nil {
			body = nil
		}
		return authFailure(provider, auth, resp.StatusCode, body)
	}
	detail := errorDetail(body)
	if readErr != nil {
		detail = fmt.Sprintf("body unreadable: %v", readErr)
	}
	return &StatusError{
		Provider:   provider,
		StatusCode: resp.StatusCode,
		Code:       codeOf(body),
		Detail:     detail,
		RetryAfter: retryAfter(resp.Header.Get("Retry-After"), time.Now()),
	}
}

// maxErrorDetailBytes caps each provider-supplied text in an error.
const maxErrorDetailBytes = 256

// cutMark ends a text cut to maxErrorDetailBytes.
const cutMark = "…"

// errorDetail extracts the message from a provider error body.
func errorDetail(body []byte) string {
	var env struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &env) == nil && len(env.Error) > 0 {
		var obj apiError
		if json.Unmarshal(env.Error, &obj) == nil && obj.Message != "" {
			return oneLine(obj.Message)
		}
		var msg string
		if json.Unmarshal(env.Error, &msg) == nil && msg != "" {
			return oneLine(msg)
		}
		return "(json error body without message)"
	}
	return cmp.Or(oneLine(string(body)), "(empty body)")
}

// oneLine collapses whitespace runs and cuts to maxErrorDetailBytes.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxErrorDetailBytes {
		return s
	}
	cut := maxErrorDetailBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + cutMark
}

// apiError is the OpenAI-style error object providers stream.
type apiError struct {
	Type    string    `json:"type,omitempty"`
	Code    errorCode `json:"code,omitempty"`
	Param   string    `json:"param,omitempty"`
	Message string    `json:"message,omitempty"`
}

// detail renders e's code, param and message, each bounded.
func (e apiError) detail() string {
	msg := cmp.Or(oneLine(e.Message), "(no message)")
	code := e.code()
	switch {
	case code == "":
		return msg
	case e.Param != "":
		return fmt.Sprintf("%s (param %s): %s", code, oneLine(e.Param), msg)
	default:
		return code + ": " + msg
	}
}

// code is the provider's error code, else its type.
func (e apiError) code() string {
	return oneLine(cmp.Or(string(e.Code), e.Type))
}

// streamError is e as a *StreamError, without its provider.
func (e apiError) streamError() *StreamError {
	return &StreamError{Code: e.code(), Detail: e.detail(), class: oneLine(e.Type)}
}

// errorCode decodes a JSON string or number as text.
type errorCode string

// UnmarshalJSON accepts a JSON string or number.
func (c *errorCode) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*c = errorCode(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("error code: want string or number, got %s", oneLine(string(b)))
	}
	*c = errorCode(n)
	return nil
}

// authFailure invalidates a 401's credential and returns an [AuthError].
func authFailure(provider string, auth Auth, statusCode int, body []byte) error {
	if inv, ok := auth.(CredentialInvalidator); ok {
		inv.Invalidate()
	}
	return parseAuthError(provider, statusCode, body)
}

// sseReader sends body's events on ch, without keys in errors.
type sseReader func(ctx context.Context, body io.ReadCloser, ch chan<- StreamEvent, keys sentKeys)

// startSSEReader runs read on a goroutine, returning its channel.
func startSSEReader(ctx context.Context, req *http.Request, resp *http.Response, read sseReader) <-chan StreamEvent {
	ch := make(chan StreamEvent, 16)
	go func() {
		defer func() { _ = resp.Body.Close() }() // close error dropped
		defer close(ch)
		read(ctx, resp.Body, ch, keysOf(req))
	}()
	return ch
}

// errStreamEnded reports a stream ending before its terminal event.
var errStreamEnded = errors.New("stream ended before completion")

// scanSSE feeds body's events to onEvent, hiding keys in errors.
func scanSSE(ctx context.Context, body io.ReadCloser, ch chan<- StreamEvent, provider string, keys sentKeys, onEvent func(eventType, data string) (stop bool, err error), terminal func() StreamEvent) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), sseMaxLineBytes)

	wd := newStreamWatchdog(body)
	defer wd.stop()

	if terminal == nil {
		terminal = func() StreamEvent {
			return StreamEvent{Done: true, Err: fmt.Errorf("%s: %w", provider, errStreamEnded)}
		}
	}
	var (
		eventType string
		data      []string
	)
	dispatch := func() bool {
		if len(data) == 0 {
			eventType = ""
			return false
		}
		payload := strings.Join(data, "\n")
		typ := eventType
		eventType, data = "", nil
		if payload == "[DONE]" {
			trySend(ctx, ch, terminal())
			return true
		}
		stop, err := onEvent(typ, payload)
		if err != nil {
			// A typed provider error names its provider in a field.
			if reported, ok := errors.AsType[*StreamError](err); ok {
				reported.Provider = provider
			} else {
				err = fmt.Errorf("%s: %w", provider, err)
			}
			trySend(ctx, ch, StreamEvent{Done: true, Err: keys.hide(err)})
			return true
		}
		return stop
	}

	for {
		wd.reset() // idle time is measured across the blocking read only
		if !scanner.Scan() {
			break
		}
		wd.stop() // dispatch (and downstream backpressure) is not a stall
		if ctx.Err() != nil {
			return
		}
		line := scanner.Text()
		if line == "" {
			if dispatch() {
				return
			}
			continue
		}
		// Split field name and value at the first colon.
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			eventType = value
		case "data":
			data = append(data, value)
		}
	}

	// A fired watchdog closed the body mid-read.
	if wd.fired() {
		trySend(ctx, ch, StreamEvent{Done: true, Err: errStreamStalled})
		return
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() == nil {
			trySend(ctx, ch, StreamEvent{Done: true, Err: keys.hide(fmt.Errorf("%s: read stream: %w", provider, err))})
		}
		return
	}
	if dispatch() {
		return
	}
	trySend(ctx, ch, terminal())
}

// OutputCapEscalator lets the agent raise a provider's output-token cap.
type OutputCapEscalator interface {
	// MaxTokens returns the current output-token cap.
	MaxTokens() int
	// SetMaxTokens sets the cap used on subsequent requests.
	SetMaxTokens(int)
}

// maxTokensState is a provider adapter's mutex-guarded output-token cap.
type maxTokensState struct {
	mu        sync.Mutex
	maxTokens int
}

// MaxTokens returns the current output-token cap. Safe for concurrent use.
func (s *maxTokensState) MaxTokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxTokens
}

// SetMaxTokens sets the cap for later requests; concurrency-safe.
func (s *maxTokensState) SetMaxTokens(v int) {
	s.mu.Lock()
	s.maxTokens = v
	s.mu.Unlock()
}

// Provider is an LLM backend that streams chat completions.
type Provider interface {
	// Stream sends messages and tools, returning an event channel.
	Stream(ctx context.Context, messages []Message, tools []ToolDef) (<-chan StreamEvent, error)
}

// Effort is a provider-agnostic reasoning-effort level.
type Effort string

// Effort levels, mirroring the set an agent definition may request.
const (
	EffortLow    Effort = "low"
	EffortMedium Effort = "medium"
	EffortHigh   Effort = "high"
	EffortXHigh  Effort = "xhigh"
	EffortMax    Effort = "max"
)

// IsValid reports whether e is a recognized effort level.
func (e Effort) IsValid() bool {
	switch e {
	case "", EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax:
		return true
	default:
		return false
	}
}

// openAIEffort maps e to low|medium|high, else "".
func openAIEffort(e Effort) string {
	switch e {
	case EffortLow:
		return "low"
	case EffortMedium:
		return "medium"
	case EffortHigh, EffortXHigh, EffortMax:
		return "high"
	default:
		return ""
	}
}
