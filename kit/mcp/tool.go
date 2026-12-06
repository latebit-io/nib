package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/llm"
)

// ToolNamePrefix starts every MCP tool's name.
const ToolNamePrefix = "mcp__"

// maxToolName is the longest tool name every provider accepts.
const maxToolName = 64

// maxResultBytes caps one tool reply, in bytes.
const maxResultBytes = 32 << 10

// maxArgBytes caps the argument payload of one call.
const maxArgBytes = 64 << 10

// caller is the part of [Client] a tool needs.
type caller interface {
	CallToolResult(ctx context.Context, name string, args map[string]any) (ToolResult, error)
}

// tool is one server tool as an [agent.Tool].
type tool struct {
	client caller
	remote string // the name the server knows the tool by
	def    llm.ToolDef
	// readOnly is the server's readOnlyHint for it.
	readOnly bool
}

// ReadOnlyTool is a server tool reporting its read-only declaration.
type ReadOnlyTool interface {
	agent.Tool
	// ReadOnly reports the server's readOnlyHint for the tool.
	ReadOnly() bool
}

// ReadOnly implements [ReadOnlyTool].
func (t *tool) ReadOnly() bool { return t.readOnly }

// ToolName returns the model-facing name of a server's tool.
func ToolName(server, name string) string {
	return ToolNamePrefix + sanitize(server) + "__" + sanitize(name)
}

// sanitize replaces characters a provider rejects with underscores.
func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			return r
		}
		return '_'
	}, s)
}

// newTool adapts a server's tool; overlong names fail.
func newTool(client caller, server string, info ToolInfo) (agent.Tool, error) {
	name := ToolName(server, info.Name)
	if len(name) > maxToolName {
		return nil, fmt.Errorf("tool name %s is over %d characters", name, maxToolName)
	}
	return &tool{client: client, remote: info.Name, readOnly: info.ReadOnly, def: llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name:        name,
			Description: info.Description,
			Parameters:  parameters(name, info.InputSchema),
		},
	}}, nil
}

// parameters converts input schemas; unrepresentable ones become open objects.
func parameters(name string, schema json.RawMessage) llm.FunctionParams {
	open := llm.FunctionParams{Type: "object"}
	if len(schema) == 0 {
		return open
	}
	var params llm.FunctionParams
	err := json.Unmarshal(schema, &params)
	if err == nil && !representable(llm.FunctionParam{Type: "object", Properties: params.Properties}) {
		err = errors.New("a property has no single type, or an array has no items")
	}
	if err != nil {
		slog.Warn("mcp: input schema not representable, sending an open object", "tool", name, "err", err)
		return open
	}
	params.Type = "object"
	return params
}

// representable reports whether p and its descendants have types.
func representable(p llm.FunctionParam) bool {
	if p.Type == "" || (p.Type == "array" && p.Items == nil) {
		return false
	}
	if p.Items != nil && !representable(*p.Items) {
		return false
	}
	for _, child := range p.Properties {
		if !representable(child) {
			return false
		}
	}
	return true
}

// decodeArgs decodes a call's arguments object, keeping numbers' digits.
func decodeArgs(raw string) (map[string]any, error) {
	args := map[string]any{}
	if strings.TrimSpace(raw) == "" {
		return args, nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&args); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("content after the arguments object")
	}
	if args == nil {
		args = map[string]any{} // the model sent null
	}
	return args, nil
}

// Definition returns the tool's schema for the model.
func (t *tool) Definition() llm.ToolDef { return t.def }

// Execute forwards the call; server failures become error results.
func (t *tool) Execute(ctx context.Context, call llm.ToolCall) agent.ToolResult {
	raw := call.Function.Arguments
	if len(raw) > maxArgBytes {
		return agent.ToolResult{Content: "Error: arguments too large", IsError: true}
	}
	args, err := decodeArgs(raw)
	if err != nil {
		return agent.ToolResult{Content: fmt.Sprintf("Error: invalid arguments: %v", err), IsError: true}
	}
	result, err := t.client.CallToolResult(ctx, t.remote, args)
	if err != nil {
		return agent.ToolResult{Content: fmt.Sprintf("Error: %v", err), IsError: true}
	}
	out := agent.ToolResult{Content: capText(result.Text), IsError: result.IsError}
	if len(result.Images) > 0 {
		out.Media = &agent.Media{Images: result.Images}
	}
	return out
}

// capText cuts a reply to [maxResultBytes].
func capText(text string) string { return truncate(text, maxResultBytes, "\n[... output truncated]") }

// truncate cuts text to n bytes, rune-aligned, appending mark.
func truncate(text string, n int, mark string) string {
	if len(text) <= n {
		return text
	}
	return strings.ToValidUTF8(text[:n], "") + mark
}
