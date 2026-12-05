// Package acp serves an agent to an editor over the Agent Client
// Protocol: JSON-RPC on stdin and stdout, carrying the conversation, the
// tool calls and the questions. Version 1, as far as nib uses it.
package acp

import "encoding/json"

// ProtocolVersion is the protocol's major version this package speaks.
const ProtocolVersion = 1

// The protocol's own error codes, beside JSON-RPC's.
const (
	// CodeAuthRequired: the person must sign in before a session opens.
	CodeAuthRequired = -32000
	// CodeNotFound: no such session, or no such file.
	CodeNotFound = -32002
)

// Implementation names one side of the connection.
type Implementation struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"` // required of an agent
}

// ClientCapabilities is what the editor offers. A part left out is not
// offered.
type ClientCapabilities struct {
	FS struct {
		ReadTextFile  bool `json:"readTextFile"`
		WriteTextFile bool `json:"writeTextFile"`
	} `json:"fs"`
	Auth struct {
		// Terminal: the editor can run the agent's command for a sign-in.
		Terminal bool `json:"terminal"`
	} `json:"auth"`
}

type initializeParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
}

type initializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities agentCapabilities `json:"agentCapabilities"`
	AuthMethods       []AuthMethod      `json:"authMethods"`
	AgentInfo         Implementation    `json:"agentInfo"`
}

type agentCapabilities struct {
	PromptCapabilities struct {
		Image           bool `json:"image"`
		EmbeddedContext bool `json:"embeddedContext"`
	} `json:"promptCapabilities"`
	MCPCapabilities struct {
		HTTP bool `json:"http"`
	} `json:"mcpCapabilities"`
	SessionCapabilities struct {
		Close struct{} `json:"close"`
	} `json:"sessionCapabilities"`
}

// AuthMethod is one way to sign in. A terminal method is run by the
// editor: the agent's own command with Args added, success by exit code.
type AuthMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Type is [AuthTerminal], or empty for a method the agent runs itself.
	Type string   `json:"type,omitempty"`
	Args []string `json:"args,omitempty"`
}

// AuthTerminal is [AuthMethod.Type] for a method the editor runs.
const AuthTerminal = "terminal"

// MCPServer is a server the editor asks the session to use: a program
// when Command is set, else an HTTP endpoint.
type MCPServer struct {
	// Type is "http" or "sse" for an endpoint; empty for a program.
	Type    string      `json:"type,omitempty"`
	Name    string      `json:"name"`
	Command string      `json:"command,omitempty"`
	Args    []string    `json:"args,omitempty"`
	Env     []NameValue `json:"env,omitempty"`
	URL     string      `json:"url,omitempty"`
	Headers []NameValue `json:"headers,omitempty"`
}

// NameValue is one environment variable or header.
type NameValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type newSessionParams struct {
	Cwd        string      `json:"cwd"`
	MCPServers []MCPServer `json:"mcpServers"`
}

type newSessionResult struct {
	SessionID     string         `json:"sessionId"`
	Modes         *modeState     `json:"modes,omitempty"`
	ConfigOptions []configOption `json:"configOptions,omitempty"`
}

// Mode is one way a session can behave, which the editor lets the
// person choose.
type Mode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type modeState struct {
	CurrentModeID  string `json:"currentModeId"`
	AvailableModes []Mode `json:"availableModes"`
}

// modeConfig is the id of the config option that carries the mode, for
// editors that read options and not modes.
const modeConfig = "mode"

type configOption struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Category     string         `json:"category,omitempty"`
	Type         string         `json:"type"`
	CurrentValue string         `json:"currentValue"`
	Options      []configChoice `json:"options"`
}

type configChoice struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type sessionParams struct {
	SessionID string `json:"sessionId"`
}

type setModeParams struct {
	SessionID string `json:"sessionId"`
	ModeID    string `json:"modeId"`
}

type setConfigParams struct {
	SessionID string          `json:"sessionId"`
	ConfigID  string          `json:"configId"`
	Value     json.RawMessage `json:"value"`
}

type setConfigResult struct {
	ConfigOptions []configOption `json:"configOptions"`
}

type promptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

type promptResult struct {
	StopReason StopReason `json:"stopReason"`
}

// StopReason says why a prompt's turn ended.
type StopReason string

// The stop reasons nib gives.
const (
	EndTurn         StopReason = "end_turn"
	MaxTokens       StopReason = "max_tokens"
	MaxTurnRequests StopReason = "max_turn_requests"
	Cancelled       StopReason = "cancelled"
)

// ContentBlock is one part of a message: text, an image, a link to a
// resource, or a resource with its text.
type ContentBlock struct {
	// Type is "text", "image", "resource_link" or "resource"; other
	// types are not offered and are passed over.
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	// Data is an image's bytes, base64 in JSON, and MimeType its type.
	Data     []byte    `json:"data,omitempty"`
	MimeType string    `json:"mimeType,omitempty"`
	URI      string    `json:"uri,omitempty"`
	Name     string    `json:"name,omitempty"`
	Resource *Resource `json:"resource,omitempty"`
}

// Resource is a resource sent with its content.
type Resource struct {
	URI  string `json:"uri"`
	Text string `json:"text,omitempty"`
}

// textBlock is a text content block.
func textBlock(text string) *ContentBlock { return &ContentBlock{Type: "text", Text: text} }

// updateParams is a session/update. Update is one of the update types
// below; each names its kind in SessionUpdate.
type updateParams struct {
	SessionID string `json:"sessionId"`
	Update    any    `json:"update"`
}

// The kinds of update nib sends.
const (
	updateMessage  = "agent_message_chunk"
	updateThought  = "agent_thought_chunk"
	updateToolCall = "tool_call"
	updateToolDone = "tool_call_update"
	updateCommands = "available_commands_update"
	updateMode     = "current_mode_update"
	updateConfig   = "config_option_update"
	updateUsage    = "usage_update"
	updatePlan     = "plan"
)

type chunkUpdate struct {
	SessionUpdate string        `json:"sessionUpdate"`
	Content       *ContentBlock `json:"content"`
}

type toolUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	toolCall
}

type commandsUpdate struct {
	SessionUpdate     string             `json:"sessionUpdate"`
	AvailableCommands []availableCommand `json:"availableCommands"`
}

type modeUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	CurrentModeID string `json:"currentModeId"`
}

type configUpdate struct {
	SessionUpdate string         `json:"sessionUpdate"`
	ConfigOptions []configOption `json:"configOptions"`
}

// planUpdate is the agent's plan, whole, as its to-do list stands.
type planUpdate struct {
	SessionUpdate string      `json:"sessionUpdate"`
	Entries       []PlanEntry `json:"entries"`
}

type usageUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	Used          int    `json:"used"`
	Size          int    `json:"size"`
}

type availableCommand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Kind sorts a tool call for the editor's icons and grouping.
type Kind string

// The kinds nib's tools have.
const (
	KindRead    Kind = "read"
	KindEdit    Kind = "edit"
	KindSearch  Kind = "search"
	KindExecute Kind = "execute"
	KindOther   Kind = "other"
)

// The states a tool call goes through.
const (
	statusPending   = "pending"
	statusCompleted = "completed"
	statusFailed    = "failed"
)

// toolCall is a tool call as the editor is told of it: whole when it
// starts, and only what changed after.
type toolCall struct {
	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title,omitempty"`
	Name       string          `json:"name,omitempty"`
	Kind       Kind            `json:"kind,omitempty"`
	Status     string          `json:"status,omitempty"`
	Content    []toolContent   `json:"content,omitempty"`
	Locations  []Location      `json:"locations,omitempty"`
	RawInput   json.RawMessage `json:"rawInput,omitempty"`
}

// Location is a place in a file a tool call touches. Path is absolute;
// Line starts at 1 and is left out when the call names none.
type Location struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// toolContent is what a tool call shows: text, or a change to a file.
type toolContent struct {
	Type    string        `json:"type"` // "content" or "diff"
	Content *ContentBlock `json:"content,omitempty"`
	Path    string        `json:"path,omitempty"`
	OldText *string       `json:"oldText,omitempty"`
	NewText *string       `json:"newText,omitempty"`
}

type permissionParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  toolCall           `json:"toolCall"`
	Options   []permissionOption `json:"options"`
}

type permissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

type permissionResult struct {
	Outcome struct {
		Outcome  string `json:"outcome"` // "selected" or "cancelled"
		OptionID string `json:"optionId"`
	} `json:"outcome"`
}

type readFileParams struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
}

type readFileResult struct {
	Content string `json:"content"`
}

type writeFileParams struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
	Content   string `json:"content"`
}
