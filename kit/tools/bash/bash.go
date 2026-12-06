// Package bash provides a guarded shell tool for agents.
package bash

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/ai/llm"
)

// defaultBashTimeout is the timeout of a command given none.
const defaultBashTimeout = 30 * time.Second

// maxBashTimeout is the absolute maximum timeout the agent can request.
const maxBashTimeout = 120 * time.Second

// maxBashHead is the byte budget for the output's start.
const maxBashHead = 4 * 1024

// maxBashTail is the byte budget for the output's end.
const maxBashTail = 4 * 1024

// Tool executes LLM shell commands in a project directory.
type Tool struct {
	projectRoot string
	// approvalManaged lets file-write and destructive commands pass the guards.
	approvalManaged bool
	// approved, when set, says whether the person allowed one call.
	approved func(call llm.ToolCall) bool
}

// Option configures a [Tool] at construction.
type Option func(*Tool)

// ApprovalManaged marks the tool as wrapped by per-command approval.
func ApprovalManaged() Option {
	return func(t *Tool) { t.approvalManaged = true }
}

// ApprovedBy runs file-write or destructive commands that approved allows.
func ApprovedBy(approved func(call llm.ToolCall) bool) Option {
	return func(t *Tool) { t.approved = approved }
}

// CommandOf returns the command in a call's raw arguments.
func CommandOf(arguments string) string {
	var args bashArgs
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return ""
	}
	return args.Command
}

// Name is the tool's name.
const Name = "bash"

// ArgsOf returns the raw arguments that run command.
func ArgsOf(command string) string {
	data, err := json.Marshal(bashArgs{Command: command})
	if err != nil {
		panic(err) // a struct of one string always encodes
	}
	return string(data)
}

// New creates a [Tool] rooted at the given project directory.
func New(projectRoot string, opts ...Option) *Tool {
	t := &Tool{projectRoot: projectRoot}
	for _, o := range opts {
		o(t)
	}
	return t
}

// allowsRisky reports whether file-write or destructive commands may run.
func (t *Tool) allowsRisky(call llm.ToolCall) bool {
	return t.approvalManaged || (t.approved != nil && t.approved(call))
}

// Definition returns the OpenAI-compatible tool schema for bash.
func (t *Tool) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name: Name,
			Description: "Execute a shell command in the project directory. " +
				"Use this to verify edits compile (go build ./...), run tests (go test ./...), " +
				"check formatting, or explore the project. " +
				"Do NOT use for destructive operations (rm -rf, git push) unless the developer explicitly asked.",
			Parameters: llm.FunctionParams{
				Type: "object",
				Properties: map[string]llm.FunctionParam{
					"command": {
						Type:        "string",
						Description: "The shell command to execute (e.g. \"go build ./...\").",
					},
					"timeout": {
						Type:        "integer",
						Description: "Optional timeout in seconds (default 30, max 120).",
					},
				},
				Required: []string{"command"},
			},
		},
	}
}

type bashArgs struct {
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
}

// Execute runs a shell command, returning its combined output.
func (t *Tool) Execute(ctx context.Context, call llm.ToolCall) agent.ToolResult {
	var args bashArgs
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return errorResult(fmt.Sprintf("Error: invalid arguments: %v", err))
	}
	if args.Command == "" {
		return errorResult("Error: command is required")
	}

	if class, msg := Classify(args.Command); msg != "" && (class == GuardSearch || !t.allowsRisky(call)) {
		// Logs the guard's classification and a redacted command preview.
		slog.Warn("bash: blocked by guard",
			"reason", firstLine(msg),
			"preview", redactCommandPreview(args.Command))
		return errorResult(msg)
	}

	timeout := defaultBashTimeout
	if args.Timeout > 0 {
		timeout = time.Duration(args.Timeout) * time.Second
		if timeout > maxBashTimeout {
			timeout = maxBashTimeout
		}
	}

	slog.Debug("bash: executing", "preview", redactCommandPreview(args.Command), "timeout", timeout)

	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "sh", "-c", args.Command)
	cmd.Dir = t.projectRoot
	// Exports the project root under both variable names.
	cmd.Env = append(os.Environ(), brand.EnvPrefix+"PROJECT_DIR="+t.projectRoot, "CLAUDE_PROJECT_DIR="+t.projectRoot)

	// The command's whole process group is killed on cancel.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	// Pipes get one second to drain after exit.
	cmd.WaitDelay = time.Second

	// Captures the head and tail of the output.
	htw := newHeadTailWriter(maxBashHead, maxBashTail)
	cmd.Stdout = htw
	cmd.Stderr = htw

	err := cmd.Run()

	output := htw.String()

	exitCode := 0
	if err != nil {
		// The timeout is checked before the exit code.
		if cmdCtx.Err() == context.DeadlineExceeded {
			// Logs the redacted preview, not the verbatim command.
			slog.Warn("bash: command timed out",
				"preview", redactCommandPreview(args.Command),
				"timeout", timeout)
			return errorResult(fmt.Sprintf("Error: command timed out after %s\n\n%s", timeout, output))
		}
		if ctx.Err() != nil {
			return errorResult("Error: cancelled")
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			return errorResult(fmt.Sprintf("Error: %v\n\n%s", err, output))
		}
	}

	slog.Debug("bash: completed", "preview", redactCommandPreview(args.Command), "exit_code", exitCode, "output_len", len(output))

	if exitCode != 0 {
		return errorResult(fmt.Sprintf("Exit code: %d\n\n%s", exitCode, output))
	}
	if output == "" {
		return textResult("(no output)")
	}
	return textResult(output)
}

func textResult(content string) agent.ToolResult {
	return agent.ToolResult{Content: content}
}

func errorResult(content string) agent.ToolResult {
	return agent.ToolResult{Content: content, IsError: true}
}

// headTailWriter keeps a stream's head and tail bytes.
type headTailWriter struct {
	mu       sync.Mutex
	head     []byte
	headCap  int
	tail     []byte // circular ring buffer
	tailCap  int
	tailPos  int // next write position in ring
	tailFull bool
	total    int // total bytes written (for collapse message)
}

// newHeadTailWriter returns a writer sized by headSize and tailSize.
func newHeadTailWriter(headSize, tailSize int) *headTailWriter {
	return &headTailWriter{
		head:    make([]byte, 0, headSize),
		headCap: headSize,
		tail:    make([]byte, tailSize),
		tailCap: tailSize,
	}
}

// Write implements io.Writer, always returning len(p), nil; concurrency-safe.
func (w *headTailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	n := len(p)
	w.total += n

	// Fill head first.
	if len(w.head) < w.headCap {
		room := w.headCap - len(w.head)
		if room >= len(p) {
			w.head = append(w.head, p...)
			return n, nil
		}
		w.head = append(w.head, p[:room]...)
		p = p[room:]
	}

	// Remainder goes into the circular tail buffer.
	for len(p) > 0 {
		chunk := w.tailCap - w.tailPos
		if chunk > len(p) {
			chunk = len(p)
		}
		copy(w.tail[w.tailPos:w.tailPos+chunk], p[:chunk])
		w.tailPos += chunk
		if w.tailPos >= w.tailCap {
			w.tailPos = 0
			w.tailFull = true
		}
		p = p[chunk:]
	}

	return n, nil
}

// String returns the captured output; call after writing ends.
func (w *headTailWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()

	headStr := string(w.head)

	// No overflow — everything fit in head.
	if w.total <= w.headCap {
		return headStr
	}

	// Reconstruct tail from the circular buffer.
	var tailStr string
	if w.tailFull {
		// Ring wrapped: data is [tailPos..end] + [0..tailPos].
		tailStr = string(w.tail[w.tailPos:]) + string(w.tail[:w.tailPos])
	} else {
		tailStr = string(w.tail[:w.tailPos])
	}

	dropped := w.total - len(w.head) - len(tailStr)
	if dropped <= 0 {
		// Everything fit in head and tail.
		return headStr + tailStr
	}
	return fmt.Sprintf("%s\n\n[... %d bytes collapsed — showing first %d and last %d bytes ...]\n\n%s",
		headStr, dropped, len(w.head), len(tailStr), tailStr)
}

// PromptGuidelines returns the tool's usage bullets for system prompts.
func (t *Tool) PromptGuidelines() []string {
	if t.approvalManaged {
		return []string{
			"`bash` is for build/test commands — not for editing files, not for searching code. " +
				"Destructive or file-writing commands are proposed to the developer for approval before they run; " +
				"prefer the edit tools and only propose such commands when the task genuinely needs them.",
		}
	}
	return []string{
		"`bash` is for build/test commands — not for editing files, not for searching code, not for destructive ops without explicit developer ask.",
	}
}
