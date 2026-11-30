package main

import "github.com/latebit-io/nib/ai/brand"

// Environment variables only this binary reads.
const (
	// envMCP carries MCP servers inline: "name=command arg;name2=...".
	envMCP = brand.EnvPrefix + "MCP"
	// envToolOutputCapDisabled, set non-empty, leaves old oversize tool
	// output in the conversation: the kill switch of the cap.
	envToolOutputCapDisabled = brand.EnvPrefix + "TOOL_OUTPUT_CAP_DISABLED"
	// envTaskTokenBudget caps the tokens a session's runs may use; unset,
	// zero or negative is no cap, and a non-integer is refused at startup.
	envTaskTokenBudget = brand.EnvPrefix + "TASK_TOKEN_BUDGET"
	// envMemory set to "off" keeps nib from installing or updating its
	// bundled memory plugin; one already installed still runs.
	envMemory = brand.EnvPrefix + "MEMORY"
)
