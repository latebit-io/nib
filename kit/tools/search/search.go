// Package search provides a kit-generic project search tool. The tool
// wraps a caller-supplied [SearchFunc] so the search backend is
// injected at construction — kit carries no engine/ dependency.
// Any kit-based agent can register it with whatever search
// implementation fits (ripgrep wrapper, LSP workspace/symbol, etc.).
package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/llm"
)

// maxPreviewBytes caps the result text returned to the LLM.
const maxPreviewBytes = 8 * 1024

// DefaultMaxResults is the default cap on search results.
const DefaultMaxResults = 200

// Result represents a single search match.
type Result struct {
	Path string // file path relative to the search root
	Line int    // 1-indexed line number
	Text string // matched line content
}

// Options controls search behavior.
type Options struct {
	CaseSensitive bool   // match case exactly; default insensitive
	Regex         bool   // treat pattern as a regular expression; default literal
	MaxResults    int    // cap on returned matches; 0 means backend default
	FileGlob      string // filter files by glob (e.g. "*.go"); empty matches all
}

// ErrIncomplete is in the chain of the error a [SearchFunc] returns
// beside valid results when it could not cover the whole tree.
var ErrIncomplete = errors.New("the search is incomplete")

// SearchFunc performs a text search under root for the given pattern.
// Results returned with an [ErrIncomplete] error are still shown.
type SearchFunc func(ctx context.Context, root, pattern string, opts Options) ([]Result, error)

// Tool lets the LLM search for text patterns across the project.
type Tool struct {
	projectRoot string
	search      SearchFunc
}

// New creates a search tool rooted at projectRoot using the given
// search backend.
func New(projectRoot string, fn SearchFunc) *Tool {
	if fn == nil {
		panic("search.New: nil SearchFunc")
	}
	return &Tool{projectRoot: projectRoot, search: fn}
}

// Definition returns the tool schema for the LLM.
func (t *Tool) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name:        "search_project",
			Description: "Search for a text pattern across the project's files; files that .gitignore leaves out are not searched, so no match does not mean the text is absent from them. Returns matching lines with file paths and line numbers. Use this to find function definitions, string occurrences, imports, TODOs, or any text pattern across the codebase.",
			Parameters: llm.FunctionParams{
				Type: "object",
				Properties: map[string]llm.FunctionParam{
					"pattern": {
						Type:        "string",
						Description: "The text or regex pattern to search for.",
					},
					"regex": {
						Type:        "boolean",
						Description: "Treat pattern as a regular expression. Default: false (literal match).",
					},
					"case_sensitive": {
						Type:        "boolean",
						Description: "Case-sensitive matching. Default: false.",
					},
					"file_glob": {
						Type:        "string",
						Description: "Filter files by glob pattern (e.g. \"*.go\", \"*.ts\"). Default: all files.",
					},
				},
				Required: []string{"pattern"},
			},
		},
	}
}

type searchArgs struct {
	Pattern       string `json:"pattern"`
	Regex         bool   `json:"regex"`
	CaseSensitive bool   `json:"case_sensitive"`
	FileGlob      string `json:"file_glob"`
}

// Execute runs the search and returns formatted results.
func (t *Tool) Execute(ctx context.Context, call llm.ToolCall) agent.ToolResult {
	var args searchArgs
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return agent.ToolResult{Content: fmt.Sprintf("Error: invalid arguments: %v", err), IsError: true}
	}
	if args.Pattern == "" {
		return agent.ToolResult{Content: "Error: pattern is required", IsError: true}
	}

	results, err := t.search(ctx, t.projectRoot, args.Pattern, Options{
		CaseSensitive: args.CaseSensitive,
		Regex:         args.Regex,
		MaxResults:    DefaultMaxResults,
		FileGlob:      args.FileGlob,
	})
	incomplete := ""
	if errors.Is(err, ErrIncomplete) {
		incomplete = fmt.Sprintf("\n[%v; narrow it with file_glob]", err)
		err = nil
	}
	if err != nil {
		return agent.ToolResult{Content: fmt.Sprintf("Error: %v", err), IsError: true}
	}
	if len(results) == 0 {
		return agent.ToolResult{Content: "No matches found." + incomplete}
	}

	const truncSuffix = "\n\n[... truncated — use read_file for full content]"
	limit := maxPreviewBytes - len(truncSuffix) - len(incomplete)

	var sb strings.Builder
	fmt.Fprintf(&sb, "%d match(es) found:\n\n", len(results))
	for _, r := range results {
		line := fmt.Sprintf("%s:%d: %s\n", r.Path, r.Line, r.Text)
		if sb.Len()+len(line) > limit {
			sb.WriteString(truncSuffix)
			return agent.ToolResult{Content: sb.String() + incomplete}
		}
		sb.WriteString(line)
	}

	return agent.ToolResult{Content: sb.String() + incomplete}
}

// PromptGuidelines returns the usage bullets this tool contributes to a
// consumer's system prompt (kit.PromptContributor, satisfied
// structurally — this package cannot import kit).
func (t *Tool) PromptGuidelines() []string {
	return []string{
		"For code search use `search_project` (not bash with `grep`/`find`/`rg`).",
	}
}
