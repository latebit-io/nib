// Package mcp connects agents to Model Context Protocol servers.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"os/exec"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit/elicit"
)

// legacyVersion is the newest revision that starts with initialize.
const legacyVersion = "2025-11-25"

// closeGrace bounds each of Close's waits; tests change it.
var closeGrace = 5 * time.Second

// ErrClientClosed is what [Client] methods return once disconnected.
var ErrClientClosed = errors.New("mcp: client closed")

// ToolInfo describes a tool exposed by an MCP server.
type ToolInfo struct {
	// Name is the tool identifier.
	Name string
	// Description explains what the tool does.
	Description string
	// InputSchema is the JSON Schema for the tool's parameters.
	InputSchema json.RawMessage
	// ReadOnly is the server's readOnlyHint: the tool changes nothing.
	ReadOnly bool
}

// ToolResult is the outcome of a tool invocation.
type ToolResult struct {
	Text    string
	Images  []llm.Image
	IsError bool
}

// ServerInfo is a server's self-description, given on connect.
type ServerInfo struct {
	// Protocol is the revision in use.
	Protocol string
	// Instructions describe how to use the server, for the model.
	Instructions string
	// Tools, Prompts and Resources say which features the server offers.
	Tools, Prompts, Resources bool
}

// Change is what a server says has changed.
type Change int

const (
	// ToolsChanged: the server's tool list changed.
	ToolsChanged Change = iota
	// PromptsChanged: its prompt list changed.
	PromptsChanged
)

// Client is a connection to one MCP server.
type Client struct {
	// transport returns a new transport per connection attempt.
	transport func() sdk.Transport
	stdio     bool

	mu       sync.Mutex
	session  *sdk.ClientSession
	closed   bool
	process  *exec.Cmd // the stdio server's latest process
	ask      elicit.Asker
	onChange func(Change)
	missed   []Change // changes announced before anyone watched
}

// NewStdioClient prepares a server subprocess, started by [Client.Initialize].
func NewStdioClient(command string, args []string, env []string) (*Client, error) {
	if _, err := exec.LookPath(command); err != nil {
		return nil, fmt.Errorf("mcp: start %q: %w", command, err)
	}
	c := &Client{stdio: true}
	c.transport = func() sdk.Transport {
		cmd := exec.Command(command, args...)
		if len(env) > 0 {
			cmd.Env = env
		}
		c.mu.Lock()
		c.process = cmd
		c.mu.Unlock()
		return &sdk.CommandTransport{Command: cmd, TerminateDuration: closeGrace}
	}
	return c, nil
}

// Initialize connects, newest revision first, then the earlier handshake.
func (c *Client) Initialize(ctx context.Context) error {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrClientClosed
	}
	client := c.sdkClient()
	session, err := client.Connect(ctx, c.transport(), nil)
	if err != nil && c.stdio && ctx.Err() == nil && errors.Is(err, sdk.ErrConnectionClosed) {
		slog.Debug("mcp: server exited; starting it again with the earlier handshake", "err", err)
		session, err = client.Connect(ctx, c.transport(), &sdk.ClientSessionOptions{ProtocolVersion: legacyVersion})
	}
	if err != nil {
		return fmt.Errorf("mcp: connect: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		// Closed while connecting: the new session is closed.
		return errors.Join(ErrClientClosed, session.Close())
	}
	c.session = session
	return nil
}

// sdkClient builds the SDK client with this Client's handlers.
func (c *Client) sdkClient() *sdk.Client {
	return sdk.NewClient(&sdk.Implementation{Name: brand.Name, Version: version()}, &sdk.ClientOptions{
		// Both elicitation modes are offered; roots are not.
		Capabilities: &sdk.ClientCapabilities{Elicitation: &sdk.ElicitationCapabilities{
			Form: &sdk.FormElicitationCapabilities{}, URL: &sdk.URLElicitationCapabilities{},
		}},
		ElicitationHandler: c.handleElicit,
		// Tool and prompt list changes are followed, not resources.
		ToolListChangedHandler:   func(context.Context, *sdk.ToolListChangedRequest) { c.changed(ToolsChanged) },
		PromptListChangedHandler: func(context.Context, *sdk.PromptListChangedRequest) { c.changed(PromptsChanged) },
	})
}

// version is the kit module's version, for clientInfo.
func version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/latebit-io/nib/kit" {
				return dep.Version
			}
		}
	}
	return "devel"
}

// active returns the connected session, or why there is none.
func (c *Client) active() (*sdk.ClientSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.closed:
		return nil, ErrClientClosed
	case c.session == nil:
		return nil, errors.New("mcp: not initialized")
	}
	return c.session, nil
}

// wrap maps the SDK's closed-connection error onto [ErrClientClosed].
func wrap(err error) error {
	if errors.Is(err, sdk.ErrConnectionClosed) {
		return fmt.Errorf("%w: %w", ErrClientClosed, err)
	}
	return err
}

// Server returns what the server said about itself.
func (c *Client) Server() ServerInfo {
	session, err := c.active()
	if err != nil {
		return ServerInfo{}
	}
	res := session.InitializeResult()
	if res == nil {
		return ServerInfo{}
	}
	info := ServerInfo{Protocol: res.ProtocolVersion, Instructions: res.Instructions}
	if caps := res.Capabilities; caps != nil {
		info.Tools, info.Prompts, info.Resources = caps.Tools != nil, caps.Prompts != nil, caps.Resources != nil
	}
	return info
}

// Watch sets the callback for the server's list changes.
func (c *Client) Watch(onChange func(Change)) {
	c.mu.Lock()
	c.onChange = onChange
	missed := c.missed
	c.missed = nil
	c.mu.Unlock()
	for _, change := range missed {
		onChange(change)
	}
}

// changed gives the watcher a change, or keeps it.
func (c *Client) changed(change Change) {
	c.mu.Lock()
	onChange := c.onChange
	if onChange == nil && !slices.Contains(c.missed, change) {
		c.missed = append(c.missed, change)
	}
	c.mu.Unlock()
	if onChange != nil {
		onChange(change)
	}
}

// ListTools discovers the tools available on the MCP server.
func (c *Client) ListTools(ctx context.Context) ([]ToolInfo, error) {
	return collect(ctx, c, (*sdk.ClientSession).Tools, 0, func(t *sdk.Tool) (ToolInfo, error) {
		schema, err := json.Marshal(t.InputSchema)
		if err != nil {
			return ToolInfo{}, fmt.Errorf("mcp: tool %s: input schema: %w", t.Name, err)
		}
		info := ToolInfo{Name: t.Name, Description: t.Description, InputSchema: schema}
		if t.Annotations != nil {
			info.ReadOnly = t.Annotations.ReadOnlyHint
		}
		return info, nil
	})
}

// collect converts a paginated listing's items, up to limit.
func collect[P, T, U any](ctx context.Context, c *Client, list func(*sdk.ClientSession, context.Context, P) iter.Seq2[T, error], limit int, convert func(T) (U, error)) ([]U, error) {
	session, err := c.active()
	if err != nil {
		return nil, err
	}
	var zero P
	var out []U
	for item, err := range list(session, ctx, zero) {
		if err != nil {
			return nil, wrap(err)
		}
		u, err := convert(item)
		if err != nil {
			return nil, err
		}
		if out = append(out, u); limit > 0 && len(out) == limit {
			break
		}
	}
	return out, nil
}

// CallTool invokes a tool and returns its text.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	r, err := c.CallToolResult(ctx, name, args)
	if err != nil {
		return "", err
	}
	return r.Text, nil
}

// CallToolResult invokes a tool, returning text, images and isError.
func (c *Client) CallToolResult(ctx context.Context, name string, args map[string]any) (ToolResult, error) {
	session, err := c.active()
	if err != nil {
		return ToolResult{}, err
	}
	res, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return ToolResult{}, wrap(err)
	}
	text, images := renderResult(res.Content)
	if text == "" && res.StructuredContent != nil {
		data, err := json.Marshal(res.StructuredContent)
		if err != nil {
			return ToolResult{}, fmt.Errorf("mcp: tool %s: structured content: %w", name, err)
		}
		text = string(data)
	}
	return ToolResult{Text: text, Images: images, IsError: res.IsError}, nil
}

// Close ends the connection, stopping a stdio server.
func (c *Client) Close() error {
	c.mu.Lock()
	session, process := c.session, c.process
	already := c.closed
	c.closed, c.session = true, nil
	c.mu.Unlock()
	if already || session == nil {
		return nil
	}
	// The wait for session.Close is bounded by closeGrace.
	done := make(chan error, 1)
	go func() { done <- session.Close() }()
	select {
	case err := <-done:
		return err
	case <-time.After(closeGrace):
	}
	if process == nil || process.Process == nil {
		return errors.New("mcp: the server did not end its session in time")
	}
	if err := process.Process.Kill(); err != nil {
		slog.Debug("mcp: kill after grace", "err", err)
	}
	select {
	case err := <-done:
		return err
	case <-time.After(closeGrace):
		return errors.New("mcp: the server did not exit after it was killed")
	}
}
