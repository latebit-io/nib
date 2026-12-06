package main

import "github.com/latebit-io/nib/ai/brand"

// Environment variables only this binary reads.
const (
	// envMCP carries MCP servers inline: "name=command arg;name2=...".
	envMCP = brand.EnvPrefix + "MCP"
	// envToolOutputCapDisabled, set non-empty, keeps old oversize tool output.
	envToolOutputCapDisabled = brand.EnvPrefix + "TOOL_OUTPUT_CAP_DISABLED"
	// envTaskTokenBudget caps a session's tokens; non-positive means no cap.
	envTaskTokenBudget = brand.EnvPrefix + "TASK_TOKEN_BUDGET"
	// envMemory "off" skips installing and updating the memory plugin.
	envMemory = brand.EnvPrefix + "MEMORY"
)
