package llm

import (
	"encoding/json"
	"strings"
	"testing"
)

// imageTurn is a conversation with a picture from the person and one
// from a tool: a prompt, a call, two results (one with a picture), text.
func imageTurn() []Message {
	png := Image{MediaType: "image/png", Data: []byte("PNG")}
	jpg := Image{MediaType: "image/jpeg", Data: []byte("JPG")}
	return []Message{
		{Role: "user", Content: "what is this?", Images: []Image{png}},
		{Role: "assistant", ToolCalls: []ToolCall{
			{ID: "c1", Type: "function", Function: FunctionCall{Name: "shot", Arguments: "{}"}},
			{ID: "c2", Type: "function", Function: FunctionCall{Name: "ls", Arguments: "{}"}},
		}},
		{Role: "tool", ToolCallID: "c1", Content: "a screenshot", Images: []Image{jpg}},
		{Role: "tool", ToolCallID: "c2", Content: "a.go"},
		{Role: "user", Images: []Image{png}},
	}
}

// body is v as the JSON a provider is sent.
func body(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestImages_Anthropic: an image is a block in the user's message and
// inside the tool result it came with; a message of images alone has no
// empty text block.
func TestImages_Anthropic(t *testing.T) {
	a := NewAnthropicAPI("https://x", "claude-sonnet-4-5", AnthropicKeyAuth("k"), false, "")
	got := body(t, a.buildAnthropicRequest(imageTurn(), nil).Messages)
	for _, want := range []string{
		`{"role":"user","content":[{"type":"text","text":"what is this?"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"UE5H"}}]}`,
		`{"type":"tool_result","tool_use_id":"c1","content":[{"type":"text","text":"a screenshot"},{"type":"image","source":{"type":"base64","media_type":"image/jpeg","data":"SlBH"}}]}`,
		`{"type":"tool_result","tool_use_id":"c2","content":"a.go"}`,
		`{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"UE5H"}}]}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the request lacks %s:\n%s", want, got)
		}
	}
}

// TestImages_ChatCompletions: an image is a part of a user message; a
// tool message is text, and its images follow the tool messages.
func TestImages_ChatCompletions(t *testing.T) {
	got := body(t, chatMessages(hoistToolImages(imageTurn())))
	for _, want := range []string{
		`{"role":"user","content":[{"type":"text","text":"what is this?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,UE5H"}}]}`,
		`{"role":"tool","content":"a screenshot","tool_call_id":"c1"},{"role":"tool","content":"a.go","tool_call_id":"c2"},{"role":"user","content":[{"type":"text","text":"The images the tool calls above returned, in order: 1 from call c1."},{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,SlBH"}}]}`,
		`{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,UE5H"}}]}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the messages lack %s:\n%s", want, got)
		}
	}
	// Without images the messages go as they always did.
	plain := []Message{{Role: "user", Content: "hi"}, {Role: "tool", ToolCallID: "c", Content: "x"}}
	if hasImages(plain) || len(hoistToolImages(plain)) != 2 {
		t.Error("messages without images were changed")
	}
}

// TestImages_Responses: an image is an input_image part of a user
// message; a function output is text, and its images follow.
func TestImages_Responses(t *testing.T) {
	_, items := messagesToResponsesInput(imageTurn())
	got := body(t, items)
	for _, want := range []string{
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"what is this?"},{"type":"input_image","image_url":"data:image/png;base64,UE5H"}]}`,
		`{"type":"function_call_output","call_id":"c2","output":"a.go"},{"type":"message","role":"user","content":[{"type":"input_text","text":"The images the tool calls above returned, in order: 1 from call c1."},{"type":"input_image","image_url":"data:image/jpeg;base64,SlBH"}]}`,
		`{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,UE5H"}]}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the input lacks %s:\n%s", want, got)
		}
	}
}

// TestImages_Estimate: an image counts toward the size of a request.
func TestImages_Estimate(t *testing.T) {
	without := estimateMessage(Message{Role: "user", Content: "hi"})
	with := estimateMessage(Message{Role: "user", Content: "hi", Images: []Image{{}, {}}})
	if with-without != 2*imageTokens {
		t.Errorf("two images add %d tokens; want %d", with-without, 2*imageTokens)
	}
}

// TestToolImagesNote: each image is said to come from its call.
func TestToolImagesNote(t *testing.T) {
	got := toolImagesNote([]string{"a", "a", "b"})
	if want := "The images the tool calls above returned, in order: 2 from call a, 1 from call b."; got != want {
		t.Errorf("note = %q; want %q", got, want)
	}
}

// TestImages_ChatImageOnlyToolResult: a tool result of pictures alone
// still has the content a tool message must have.
func TestImages_ChatImageOnlyToolResult(t *testing.T) {
	msgs := []Message{
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Type: "function", Function: FunctionCall{Name: "shot", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "c1", Images: []Image{{MediaType: "image/png", Data: []byte("PNG")}}},
	}
	got := body(t, chatMessages(hoistToolImages(msgs)))
	if !strings.Contains(got, `{"role":"tool","content":"","tool_call_id":"c1"}`) {
		t.Errorf("the tool message lacks its content:\n%s", got)
	}
	if strings.Contains(got, `{"role":"assistant","content"`) {
		t.Errorf("the assistant's tool call gained a content field:\n%s", got)
	}
}
