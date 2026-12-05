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
	// ToolCalls are the tool calls requested by the assistant (assistant role only).
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ToolCallID identifies which tool call this result is for (tool role only).
	ToolCallID string `json:"tool_call_id,omitempty"`
	// Reasoning is the provider's reasoning trace for an assistant turn
	// (extended thinking), preserved so it can be replayed on later
	// requests. Nil for turns without one and for providers that do not
	// produce reasoning. It rides the message through history — some
	// providers (Anthropic extended thinking) REQUIRE the trace, with its
	// signature, replayed verbatim on tool-use turns or the request fails.
	// Structurally parallel to [Message.ToolCalls]: provider-produced
	// content that belongs to the assistant turn.
	Reasoning *ReasoningTrace `json:"reasoning,omitempty"`
	// Images are pictures the message carries for the model to look at: a
	// user's, or a tool result's. They are not in the JSON form: each
	// provider encodes them its own way.
	Images []Image `json:"-"`
}

// ReasoningTrace is an assistant turn's preserved reasoning, as an ordered
// list of blocks. Provider-agnostic so an OpenAI-style reasoning-item trace
// can reuse it; today only the Anthropic adapter populates it.
type ReasoningTrace struct {
	// Blocks are the reasoning blocks in the order the model produced them,
	// which must be preserved on replay.
	Blocks []ReasoningBlock
}

// ReasoningBlock is one block of a [ReasoningTrace].
type ReasoningBlock struct {
	// Type is the block kind: "thinking" (Text + Signature) or
	// "redacted_thinking" (opaque Data, no readable text).
	Type string
	// Text is the visible reasoning text for a "thinking" block.
	Text string
	// Signature is the provider's cryptographic signature over a "thinking"
	// block, required verbatim on replay.
	Signature string
	// Data is the opaque payload of a "redacted_thinking" block, replayed
	// verbatim.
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

// Usage holds token consumption data from a single LLM call.
// Populated from the provider's response when available.
//
// Field semantics are NORMALIZED across providers: regardless of
// whether the upstream API returns a gross input_tokens (OpenAI) or
// a fresh-only input_tokens (Anthropic), adapters populate
// PromptTokens with the FRESH (uncached) portion and CachedTokens
// with the cached subset. The two are disjoint. Total per-turn
// input = PromptTokens + CachedTokens.
//
// This matches opencode's `tokens.input` and pi's `input` so the
// per-turn footprint formula (input + cached + output [+
// cache_write + reasoning]) is directly comparable across the
// three tools.
type Usage struct {
	// PromptTokens is the number of FRESH (uncached) input tokens
	// — the portion paid for at the full per-token rate on this
	// turn. Disjoint from CachedTokens.
	PromptTokens int
	// CompletionTokens is the number of output tokens generated.
	CompletionTokens int
	// CachedTokens is the number of input tokens served from cache
	// at the discounted rate. Disjoint from PromptTokens. Zero
	// when caching is not active.
	CachedTokens int
	// CacheWriteTokens is the number of input tokens written to the
	// prompt cache on this turn (Anthropic cache_creation_input_tokens).
	// Billed at a premium (~1.25x the fresh input rate) over PromptTokens,
	// and disjoint from both PromptTokens and CachedTokens. Zero when no
	// cache write occurred or the provider does not report it.
	CacheWriteTokens int
}

// StreamEvent is one chunk from the LLM stream.
type StreamEvent struct {
	// Token is the text delta, empty on the final event and on one that
	// carries only Thinking.
	Token string
	// Thinking is a delta of the model's reasoning, as far as the provider
	// shows it, for a person to follow: it is not part of the answer.
	Thinking string
	// ToolCalls are the accumulated tool calls (populated when Done is true).
	ToolCalls []ToolCall
	// Reasoning is the assistant turn's reasoning trace, populated when Done
	// is true for providers that produce one (else nil). The foundation
	// copies it onto the assembled assistant [Message.Reasoning], mirroring
	// how it copies ToolCalls.
	Reasoning *ReasoningTrace
	// Done is true when the stream is complete.
	Done bool
	// Usage holds token consumption data, populated on the final event
	// when the provider reports usage. Nil when unavailable.
	Usage *Usage
	// Truncated is true when the provider stopped mid-generation because
	// the output token limit was reached. Any accumulated ToolCalls on a
	// truncated event may have incomplete arguments and must not be
	// executed — silently applying a truncated edit corrupts the file.
	Truncated bool
	// Err carries a provider-side stream failure as a terminal event:
	// a streamed error block, a payload-limit breach, a mid-stream stall,
	// or a read failure (oversized line, connection reset). When non-nil this is the final event (Done is also set) and
	// any accumulated content, tool calls, or usage may be partial.
	// Consumers must surface Err instead of treating the turn as a clean
	// completion. Nil on success.
	Err error
}

// CacheControl marks a message or tool definition for provider-level prompt
// caching. Supported by Anthropic models via OpenRouter — cached input tokens
// cost ~90% less on subsequent requests with the same prefix.
type CacheControl struct {
	// Type is the cache control type (always "ephemeral").
	Type string `json:"type"`
}

// sseMaxLineBytes caps a single SSE line. Large file content in tool
// results can push individual data lines into the megabytes.
const sseMaxLineBytes = 10 * 1024 * 1024

// maxToolArgBytes is the maximum cumulative size of streamed tool call
// arguments. Matches sseMaxLineBytes to prevent unbounded growth.
const maxToolArgBytes = sseMaxLineBytes

// maxToolCalls is the maximum number of concurrent tool calls in a single
// response. Prevents unbounded slice/map growth from malformed SSE payloads.
const maxToolCalls = 128

// maxThinkingBytes bounds a captured extended-thinking block. Generous
// (well above any real reasoning budget) but finite so a malformed or
// runaway stream cannot exhaust memory.
const maxThinkingBytes = 2 * 1024 * 1024

// sseIdleTimeout caps the wait between consecutive SSE chunks. Normal slow
// generation streams tokens well within this window; a longer gap means the
// connection has stalled mid-stream, so the watchdog tears the body down to
// fail the turn instead of hanging it forever. Generous enough not to kill a
// model that pauses to think between tokens. A var so tests can shorten it.
var sseIdleTimeout = 60 * time.Second

// streamWatchdog closes the response body when no SSE chunk has arrived
// within sseIdleTimeout, converting a silent mid-stream stall into a prompt
// read error. Callers reset it after every successful read and stop it on
// return; fired reports whether the timeout (not a normal close) triggered.
type streamWatchdog struct {
	timer   *time.Timer
	stalled atomic.Bool
}

// newStreamWatchdog starts a watchdog that closes body after sseIdleTimeout
// of inactivity. The returned watchdog must be stopped by the caller.
func newStreamWatchdog(body io.Closer) *streamWatchdog {
	w := &streamWatchdog{}
	w.timer = time.AfterFunc(sseIdleTimeout, func() {
		w.stalled.Store(true)
		_ = body.Close() // unblock the blocked read; close error is not actionable
	})
	return w
}

// reset restarts the idle countdown after a chunk is read. Once the
// watchdog has fired the body is closed; re-arming would only schedule a
// second Close, so buffered lines drain without touching the timer.
func (w *streamWatchdog) reset() {
	if w.stalled.Load() {
		return
	}
	w.timer.Reset(sseIdleTimeout)
}

// stop halts the watchdog. Safe to call after it has fired.
func (w *streamWatchdog) stop() { w.timer.Stop() }

// fired reports whether the watchdog closed the body due to a stall.
func (w *streamWatchdog) fired() bool { return w.stalled.Load() }

// errStreamStalled is the terminal error surfaced when the watchdog tears
// down a stalled stream.
var errStreamStalled = fmt.Errorf("llm: stream stalled (no data for %s)", sseIdleTimeout)

// trySend sends an event on ch, returning false if ctx is cancelled.
// Prevents SSE goroutines from blocking indefinitely when the downstream
// reader stalls or abandons the stream.
func trySend(ctx context.Context, ch chan<- StreamEvent, evt StreamEvent) bool {
	select {
	case ch <- evt:
		return true
	case <-ctx.Done():
		return false
	}
}

// openStream sends req and returns the response once the status is 200.
// A transport failure or non-200 status becomes an error prefixed with
// provider; see [handleErrorStatus] for the 401 self-heal.
func openStream(client *http.Client, req *http.Request, provider string, auth Auth) (*http.Response, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: http request: %w", provider, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, handleErrorStatus(provider, auth, resp)
	}
	return resp, nil
}

// handleErrorStatus converts a non-200 response into a typed error and
// closes the body after reading a bounded prefix for detail. A 401 is an
// [AuthError] whatever the body: the status alone drives the self-heal.
func handleErrorStatus(provider string, auth Auth, resp *http.Response) error {
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2048))
	_ = resp.Body.Close() // body drained above; close error is not actionable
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

// maxErrorDetailBytes bounds each piece of provider-supplied text (a
// non-JSON error body, a streamed error's code or message) in an error.
const maxErrorDetailBytes = 256

// errorDetail extracts the human-readable message from a provider error
// body. JSON envelopes ({"error":{"message":..}} or {"error":".."}) yield
// only their message field, never the raw payload, since some providers
// echo request details there. Anything else is surfaced as a bounded
// single-line snippet.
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
			return msg
		}
		return "(json error body without message)"
	}
	return cmp.Or(oneLine(string(body)), "(empty body)")
}

// oneLine collapses whitespace runs in provider-supplied text to single
// spaces and bounds it to maxErrorDetailBytes, cutting on a rune boundary.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxErrorDetailBytes {
		return s
	}
	cut := maxErrorDetailBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// apiError is the OpenAI-style error object providers stream inside an
// HTTP-200 response: Responses API "error" events and response.error,
// and mid-stream chat-completion chunks.
type apiError struct {
	Type    string    `json:"type,omitempty"`
	Code    errorCode `json:"code,omitempty"`
	Param   string    `json:"param,omitempty"`
	Message string    `json:"message,omitempty"`
}

// detail renders e for a terminal [StreamEvent.Err]: the code (or type)
// and param identify the failure, the message explains it. Every field is
// bounded so a hostile or echoing payload cannot bloat the error.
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

// code is the provider's error code or, when it sent none, its error type.
func (e apiError) code() string {
	return oneLine(cmp.Or(string(e.Code), e.Type))
}

// streamError is e as the typed terminal error of a stream; scanSSE fills
// in the provider.
func (e apiError) streamError() *StreamError {
	return &StreamError{Code: e.code(), Detail: e.detail(), class: oneLine(e.Type)}
}

// errorCode is an error code that providers send as a JSON string or a
// number (OpenRouter streams HTTP status codes); both decode to text.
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

// authFailure handles a 401 from any provider. Auth already refreshed
// during Authenticate, so a 401 means a dead/revoked credential: discard
// it through the optional [CredentialInvalidator] port (a no-op for static
// keys) so the next launch re-offers connect, and return a typed
// [AuthError] instead of the raw body.
func authFailure(provider string, auth Auth, statusCode int, body []byte) error {
	if inv, ok := auth.(CredentialInvalidator); ok {
		inv.Invalidate()
	}
	return parseAuthError(provider, statusCode, body)
}

// startSSEReader runs read over resp.Body on its own goroutine and returns
// the event channel it feeds. Body and channel are closed when read
// returns, so consumers can range until close.
func startSSEReader(ctx context.Context, resp *http.Response, read func(ctx context.Context, body io.ReadCloser, ch chan<- StreamEvent)) <-chan StreamEvent {
	ch := make(chan StreamEvent, 16)
	go func() {
		defer func() { _ = resp.Body.Close() }() // SSE stream done; close error is not actionable
		defer close(ch)
		read(ctx, resp.Body, ch)
	}()
	return ch
}

// errStreamEnded reports a stream whose body ended (EOF or "[DONE]")
// before the protocol's terminal event, so its output may be partial.
var errStreamEnded = errors.New("stream ended before completion")

// scanSSE drives the shared SSE read loop. It assembles events per the
// SSE spec — an optional "event:" type plus one or more "data:" lines
// joined by "\n", dispatched at the blank-line delimiter — and feeds each
// to onEvent until onEvent reports stop (having sent its own terminal
// event) or an error, ctx is cancelled, the body ends, or a read fails.
// An onEvent error becomes the terminal Err, prefixed with provider.
// A complete trailing event without a final blank line is still
// dispatched at clean EOF (lenient toward servers that omit it).
//
// Clean EOF or an OpenAI-style "[DONE]" payload emits terminal(); a nil
// terminal means the protocol has its own terminal event, so ending
// without one is errStreamEnded. A watchdog stall emits errStreamStalled;
// any other read error (oversized line, connection reset) is emitted as a
// terminal Err so the consumer sees the real cause, not a bare close.
func scanSSE(ctx context.Context, body io.ReadCloser, ch chan<- StreamEvent, provider string, onEvent func(eventType, data string) (stop bool, err error), terminal func() StreamEvent) {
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
			trySend(ctx, ch, StreamEvent{Done: true, Err: err})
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
		// Spec field split: name before the first colon, value after it
		// with at most one leading space removed; a colon-less line is a
		// field with an empty value. Comments (":"), id, retry, and
		// unknown fields are ignored.
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			eventType = value
		case "data":
			data = append(data, value)
		}
	}

	// A fired watchdog closed the body mid-read; whatever the scanner
	// reports afterwards must not read as success.
	if wd.fired() {
		trySend(ctx, ch, StreamEvent{Done: true, Err: errStreamStalled})
		return
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() == nil {
			trySend(ctx, ch, StreamEvent{Done: true, Err: fmt.Errorf("%s: read stream: %w", provider, err)})
		}
		return
	}
	if dispatch() {
		return
	}
	trySend(ctx, ch, terminal())
}

// OutputCapEscalator is an optional provider capability: the agent raises
// the output-token cap after a truncated turn and retries. Every provider
// in this package implements it; foreign providers may not, so callers
// type-assert.
type OutputCapEscalator interface {
	// MaxTokens returns the current output-token cap. Zero means the
	// field is omitted and the provider default applies.
	MaxTokens() int
	// SetMaxTokens sets the cap used on subsequent requests. Zero
	// restores the provider default where the API allows it.
	SetMaxTokens(int)
}

// maxTokensState is the mutex-guarded output-token cap embedded by every
// provider adapter to satisfy [OutputCapEscalator].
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

// SetMaxTokens updates the cap used on subsequent requests. Safe for
// concurrent use.
func (s *maxTokensState) SetMaxTokens(v int) {
	s.mu.Lock()
	s.maxTokens = v
	s.mu.Unlock()
}

// Provider abstracts an LLM backend for streaming chat completions.
//
// Implementations should pass [github.com/latebit-io/nib/kit/contracttest.Provider]
// — the fixture verifies channel closure on completion and cancel,
// no-events-after-Done, Truncated-implies-Done, and concurrent-Stream
// safety against any conforming implementation.
type Provider interface {
	// Stream sends messages with the given tool definitions and returns
	// a channel of streaming events. The channel is closed when the
	// response is complete or ctx is cancelled.
	Stream(ctx context.Context, messages []Message, tools []ToolDef) (<-chan StreamEvent, error)
}

// Effort is a provider-agnostic reasoning-effort level. Providers map it
// to their own reasoning control (OpenAI-style reasoning_effort, Anthropic
// extended-thinking budget). The empty value means "unset" — no reasoning
// field is sent and the provider's default applies. Effort is fixed at
// provider construction, like the model, since [Provider.Stream] takes no
// per-call parameters.
type Effort string

// Effort levels, mirroring the set an agent definition may request.
const (
	EffortLow    Effort = "low"
	EffortMedium Effort = "medium"
	EffortHigh   Effort = "high"
	EffortXHigh  Effort = "xhigh"
	EffortMax    Effort = "max"
)

// IsValid reports whether e is a recognized effort level, treating the
// empty value (unset) as valid. Call sites that cast an arbitrary config
// string into [Effort] can use it to fail fast on a typo (e.g. "hihg")
// instead of silently degrading to the provider default, which is what
// the providers' internal mapping does for an unrecognized value.
func (e Effort) IsValid() bool {
	switch e {
	case "", EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax:
		return true
	default:
		return false
	}
}

// openAIEffort maps an [Effort] to an OpenAI reasoning-effort value
// (low|medium|high). nib's higher tiers (xhigh, max) collapse to "high",
// the ceiling the OpenAI reasoning API accepts. Returns "" for an unset or
// unrecognized effort so the caller omits the field entirely.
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
