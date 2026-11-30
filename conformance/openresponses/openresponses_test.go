package openresponses

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/latebit-io/nib/ai/llm"
)

// object is a JSON object of a fixture.
type object = map[string]any

// exchange runs one request of nib's provider against a server that
// answers with stream, and returns the body sent and the events read.
func exchange(t *testing.T, stream []object, effort llm.Effort, maxTokens int, messages []llm.Message, tools []llm.ToolDef) ([]byte, []llm.StreamEvent) {
	t.Helper()
	var sse strings.Builder
	for i, event := range stream {
		event["sequence_number"] = i
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		sse.WriteString("event: " + event["type"].(string) + "\ndata: " + string(data) + "\n\n")
	}
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		if body, err = io.ReadAll(r.Body); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if _, err := io.WriteString(w, sse.String()); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()

	provider := llm.NewResponsesAPI(server.URL+"/v1", "a-model", llm.StaticKeyAuth("a-key"), effort)
	if maxTokens > 0 {
		provider.SetMaxTokens(maxTokens)
	}
	events, err := provider.Stream(t.Context(), messages, tools)
	if err != nil {
		t.Fatal(err)
	}
	var read []llm.StreamEvent
	for event := range events {
		read = append(read, event)
	}
	return body, read
}

// resource is a response resource in the given status. The schema
// requires every field, so all are here; with replaces some.
func resource(status string, with object) object {
	r := object{
		"id": "resp_1", "object": "response", "created_at": 1777000000, "completed_at": nil,
		"status": status, "incomplete_details": nil, "model": "a-model", "previous_response_id": nil,
		"instructions": nil, "output": []any{}, "error": nil, "tools": []any{}, "tool_choice": "auto",
		"truncation": "disabled", "parallel_tool_calls": true, "text": object{"format": object{"type": "text"}},
		"top_p": 1, "presence_penalty": 0, "frequency_penalty": 0, "top_logprobs": 0, "temperature": 1,
		"reasoning": nil, "usage": nil, "max_output_tokens": nil, "max_tool_calls": nil, "store": false,
		"background": false, "service_tier": "default", "metadata": object{}, "safety_identifier": nil,
		"prompt_cache_key": nil,
	}
	maps.Copy(r, with)
	return r
}

// usage is a response's token counts: 12 in, 4 of them cached, 5 out.
var usage = object{
	"input_tokens": 12, "output_tokens": 5, "total_tokens": 17,
	"input_tokens_details": object{"cached_tokens": 4}, "output_tokens_details": object{"reasoning_tokens": 0},
}

// completed ends a stream with a finished response.
func completed() object {
	return object{"type": "response.completed", "response": resource("completed", object{"completed_at": 1777000001, "usage": usage})}
}

// message is the events of an assistant message whose one content part,
// of kind output_text or refusal, arrives in two deltas.
func message(kind, first, second string) []object {
	text := first + second
	part := func(text string) object {
		if kind == "refusal" {
			return object{"type": "refusal", "refusal": text}
		}
		return object{"type": "output_text", "text": text, "annotations": []any{}, "logprobs": []any{}}
	}
	// Output text names its finished text "text" and carries logprobs.
	field, extra := "refusal", object{}
	if kind == "output_text" {
		field, extra = "text", object{"logprobs": []any{}}
	}
	event := func(typ string, with ...object) object {
		e := object{"type": "response." + typ, "item_id": "msg_1", "output_index": 0, "content_index": 0}
		for _, w := range with {
			maps.Copy(e, w)
		}
		return e
	}
	item := func(status string, content ...any) object {
		return object{"type": "message", "id": "msg_1", "role": "assistant", "status": status, "content": append([]any{}, content...)}
	}
	return []object{
		{"type": "response.output_item.added", "output_index": 0, "item": item("in_progress")},
		event("content_part.added", object{"part": part("")}),
		event(kind+".delta", object{"delta": first}, extra),
		event(kind+".delta", object{"delta": second}, extra),
		event(kind+".done", object{field: text}, extra),
		event("content_part.done", object{"part": part(text)}),
		{"type": "response.output_item.done", "output_index": 0, "item": item("completed", part(text))},
	}
}

// cutOff ends a stream with a response stopped at the output limit.
func cutOff() object {
	return object{"type": "response.incomplete", "response": resource("incomplete", object{
		"incomplete_details": object{"reason": "max_output_tokens"}, "usage": usage,
	})}
}

// lookup is a tool, as nib declares one.
var lookup = llm.ToolDef{Type: "function", Function: llm.FunctionDef{
	Name: "lookup", Description: "Looks a word up.",
	Parameters: llm.FunctionParams{
		Type:       "object",
		Properties: map[string]llm.FunctionParam{"word": {Type: "string", Description: "The word."}},
		Required:   []string{"word"},
	},
}}

// TestRequests: every shape of request nib's provider sends is a valid
// request body, and carries no field the specification does not have.
func TestRequests(t *testing.T) {
	t.Parallel()
	spec, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	schema, err := spec.Request()
	if err != nil {
		t.Fatal(err)
	}
	fields, err := spec.RequestFields()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		effort    llm.Effort
		maxTokens int
		messages  []llm.Message
		tools     []llm.ToolDef
		// sends are fields this request must carry, so a case cannot
		// pass by leaving out what it is there to check.
		sends []string
	}{
		{
			name:     "a question",
			messages: []llm.Message{{Role: "user", Content: "hi"}},
		},
		{
			name:   "instructions, a later system message and an effort",
			effort: llm.EffortHigh,
			messages: []llm.Message{
				{Role: "system", Content: "be brief"}, {Role: "system", Content: "also kind"}, {Role: "user", Content: "hi"},
			},
			sends: []string{"instructions", "reasoning"},
		},
		{
			name:  "tools, a call and its result",
			tools: []llm.ToolDef{lookup},
			messages: []llm.Message{
				{Role: "user", Content: "what is a nib?"},
				{Role: "assistant", Content: "I'll look.", ToolCalls: []llm.ToolCall{
					{ID: "call_1", Type: "function", Function: llm.FunctionCall{Name: "lookup", Arguments: `{"word":"nib"}`}},
				}},
				{Role: "tool", ToolCallID: "call_1", Content: "the point of a pen"},
				{Role: "assistant", Content: "The point of a pen."},
				{Role: "user", Content: "thanks"},
			},
			sends: []string{"tools"},
		},
		{
			// The cap is the caller's and is sent as given: one under the
			// release's floor of 16 is the endpoint's to refuse.
			name:      "a raised output cap",
			maxTokens: 4096,
			messages:  []llm.Message{{Role: "user", Content: "go on"}},
			sends:     []string{"max_output_tokens"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body, _ := exchange(t, []object{completed()}, tc.effort, tc.maxTokens, tc.messages, tc.tools)
			var sent object
			if err := json.Unmarshal(body, &sent); err != nil {
				t.Fatalf("the body is not a JSON object: %v\n%s", err, body)
			}
			if err := schema.Validate(sent); err != nil {
				t.Errorf("not a valid request body of release %s: %v\n%s", Release, err, body)
			}
			for field := range sent {
				if !slices.Contains(fields, field) {
					t.Errorf("the body has %q, which release %s does not: %s", field, Release, body)
				}
			}
			for _, field := range append([]string{"model", "input", "store"}, tc.sends...) {
				if _, ok := sent[field]; !ok {
					t.Errorf("the body lacks %q: %s", field, body)
				}
			}
			// A false is valid too, but the endpoint then answers with JSON.
			if sent["stream"] != true {
				t.Errorf("stream = %v; want true: %s", sent["stream"], body)
			}
		})
	}
}

// fed are the specification's stream events TestStreams sends through
// the provider; unfed are the ones it does not. Together they are all
// of them, so a release that adds an event fails until it is placed.
var unfed = []string{
	"response.output_text.annotation.added",
	"response.queued",
	"response.reasoning_summary_part.added",
	"response.reasoning_summary_part.done",
	"response.reasoning_summary_text.delta",
	"response.reasoning_summary_text.done",
}

// TestStreams: streams made of valid events of the specification are
// read as what they say. Each event is validated before it is served,
// so a fixture cannot drift from the specification either.
func TestStreams(t *testing.T) {
	t.Parallel()
	spec, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	call := object{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "lookup", "arguments": "", "status": "in_progress"}
	called := object{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "lookup", "arguments": `{"word":"nib"}`, "status": "completed"}
	tests := []struct {
		name   string
		stream []object
		// extension events are outside the specification: not validated.
		wantText      string
		wantCall      string // the arguments of the one tool call, or ""
		wantTruncated bool
		wantErr       string // part of the stream's error, or ""
		wantUsage     bool
	}{
		{
			name: "an answer and a tool call",
			stream: slices.Concat(
				[]object{
					{"type": "response.created", "response": resource("in_progress", nil)},
					{"type": "response.in_progress", "response": resource("in_progress", nil)},
				},
				message("output_text", "Hel", "lo"),
				[]object{
					{"type": "response.output_item.added", "output_index": 1, "item": call},
					{"type": "response.function_call_arguments.delta", "item_id": "fc_1", "output_index": 1, "delta": `{"word":`},
					{"type": "response.function_call_arguments.delta", "item_id": "fc_1", "output_index": 1, "delta": `"nib"}`},
					{"type": "response.function_call_arguments.done", "item_id": "fc_1", "output_index": 1, "arguments": `{"word":"nib"}`},
					{"type": "response.output_item.done", "output_index": 1, "item": called},
					completed(),
				},
			),
			wantText: "Hello", wantCall: `{"word":"nib"}`, wantUsage: true,
		},
		{
			name: "reasoning and an extension event on the way",
			stream: slices.Concat(
				[]object{
					{"type": "response.reasoning.delta", "item_id": "rs_1", "output_index": 0, "content_index": 0, "delta": "thinking"},
					{"type": "response.reasoning.done", "item_id": "rs_1", "output_index": 0, "content_index": 0, "text": "thinking"},
					{"type": "acme:trace", "detail": "an event of an implementation's own, which a client passes over"},
				},
				message("output_text", "Hel", "lo"),
				[]object{completed()},
			),
			wantText: "Hello", wantUsage: true,
		},
		{
			name:     "a refusal",
			stream:   append(message("refusal", "I can't ", "help with that."), completed()),
			wantText: "I can't help with that.", wantUsage: true,
		},
		{
			name:     "cut off at the output limit",
			stream:   append(message("output_text", "Hel", "lo"), cutOff()),
			wantText: "Hello", wantTruncated: true, wantUsage: true,
		},
		{
			// No finished item follows, so the arguments read are the
			// deltas alone: elsewhere the item's own copy replaces them.
			name: "cut off inside a tool call's arguments",
			stream: []object{
				{"type": "response.output_item.added", "output_index": 0, "item": call},
				{"type": "response.function_call_arguments.delta", "item_id": "fc_1", "output_index": 0, "delta": `{"word":`},
				cutOff(),
			},
			wantCall: `{"word":`, wantTruncated: true, wantUsage: true,
		},
		{
			name: "a failed response",
			stream: []object{
				{"type": "response.failed", "response": resource("failed", object{
					"error": object{"code": "server_error", "message": "the model fell over"},
				})},
			},
			wantErr: "the model fell over",
		},
		{
			name: "an error event",
			stream: []object{
				{"type": "error", "error": object{"type": "server_error", "code": "overloaded", "message": "try again later", "param": nil}},
			},
			wantErr: "try again later",
		},
	}

	var fed []string
	for _, tc := range tests {
		for _, event := range tc.stream {
			fed = append(fed, event["type"].(string))
		}
	}
	for _, eventType := range spec.EventTypes() {
		if slices.Contains(fed, eventType) == slices.Contains(unfed, eventType) {
			t.Errorf("stream event %q of release %s must be fed in a case or listed as unfed, and not both", eventType, Release)
		}
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, event := range tc.stream {
				eventType := event["type"].(string)
				if strings.Contains(eventType, ":") {
					continue // an extension event
				}
				schema, err := spec.Event(eventType)
				if err != nil {
					t.Fatal(err)
				}
				// Validated as it travels: through JSON, sequence number set.
				event["sequence_number"] = 0
				var wire any
				data, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(data, &wire); err != nil {
					t.Fatal(err)
				}
				if err := schema.Validate(wire); err != nil {
					t.Fatalf("the fixture's %s is not a valid event of release %s: %v\n%s", eventType, Release, err, data)
				}
			}

			_, events := exchange(t, tc.stream, "", 0, []llm.Message{{Role: "user", Content: "hi"}}, nil)
			if len(events) == 0 {
				t.Fatal("the provider read no event")
			}
			var text strings.Builder
			for _, event := range events {
				text.WriteString(event.Token)
			}
			last := events[len(events)-1]
			if !last.Done {
				t.Errorf("the stream did not end: last event %+v", last)
			}
			if text.String() != tc.wantText || last.Truncated != tc.wantTruncated || (last.Usage != nil) != tc.wantUsage {
				t.Errorf("read text %q, truncated %v, usage %+v; want %q, %v, usage %v",
					text.String(), last.Truncated, last.Usage, tc.wantText, tc.wantTruncated, tc.wantUsage)
			}
			if tc.wantUsage && last.Usage != nil && (last.Usage.PromptTokens != 8 || last.Usage.CachedTokens != 4 || last.Usage.CompletionTokens != 5) {
				t.Errorf("usage = %+v; want 8 fresh and 4 cached in, 5 out", last.Usage)
			}
			switch {
			case tc.wantErr == "" && last.Err != nil:
				t.Errorf("the stream ended in an error: %v", last.Err)
			case tc.wantErr != "" && (last.Err == nil || !strings.Contains(last.Err.Error(), tc.wantErr)):
				t.Errorf("the stream's error = %v; want one with %q", last.Err, tc.wantErr)
			}
			var calls []string
			for _, c := range last.ToolCalls {
				calls = append(calls, c.ID+" "+c.Function.Name+" "+c.Function.Arguments)
			}
			want := []string(nil)
			if tc.wantCall != "" {
				want = []string{"call_1 lookup " + tc.wantCall}
			}
			if !slices.Equal(calls, want) {
				t.Errorf("tool calls = %q; want %q", calls, want)
			}
		})
	}
}

// TestSpec: the embedded document is the release it is named for and
// has what the checks read from it.
func TestSpec(t *testing.T) {
	t.Parallel()
	spec, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := spec.Event("response.completed"); err != nil {
		t.Error(err)
	}
	if _, err := spec.Event("no.such.event"); err == nil {
		t.Error("an event the specification does not have was given a schema")
	}
	fields, err := spec.RequestFields()
	if err != nil || !slices.Contains(fields, "input") || !slices.Contains(fields, "model") {
		t.Errorf("request fields = %v, %v; want the specification's, with input and model", fields, err)
	}
}
