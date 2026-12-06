package hookrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/latebit-io/nib/kit/hookspec"
)

const (
	// defaultTimeout bounds a hook command when none is set.
	defaultTimeout = 60 * time.Second
	// maxHookOutput caps a hook's stderr and its non-JSON stdout.
	maxHookOutput = 32 << 10 // 32 KiB
	// maxHookJSON caps the stdout read as a JSON answer.
	maxHookJSON = 4 << 20
)

// Decision is a hook's outcome for the triggering action.
type Decision string

const (
	// Proceed means continue normally (a clean run with no objection).
	Proceed Decision = "proceed"
	// Deny means block the action that triggered the hook.
	Deny Decision = "deny"
	// Allow means the hook approved a tool call outright (PreToolUse).
	Allow Decision = "allow"
	// Ask has the person asked about a tool call.
	Ask Decision = "ask"
)

// Result is the outcome of running one hook command.
type Result struct {
	// Decision is the hook's choice; Deny when it blocks.
	Decision Decision
	// Reason is the hook's explanation.
	Reason string
	// Context is text the hook adds for the model.
	Context string
	// Stop: the hook asks to end the session's work.
	Stop       bool
	StopReason string
	// UpdatedInput is the tool input a PreToolUse hook substitutes.
	UpdatedInput json.RawMessage
	// Message is the hook's note for the person (systemMessage).
	Message string
	// UpdatedOutput is the tool output a PostToolUse hook substitutes.
	UpdatedOutput json.RawMessage
	// Output is the captured combined stdout+stderr (capped).
	Output string
	// ExitCode is the process exit code.
	ExitCode int
	// Err is set when the hook failed.
	Err error
}

// Runner executes command hooks.
type Runner struct {
	// Timeout is the per-hook cap.
	Timeout time.Duration
	// Dir is where hooks run; empty means the process's directory.
	Dir string
	// Env is added to every hook's environment.
	Env map[string]string
}

// Run executes a command hook with in on stdin.
func (r Runner) Run(ctx context.Context, h hookspec.Hook, in Input) Result {
	if !h.Runnable() {
		return Result{Decision: Proceed, ExitCode: -1}
	}
	payload, err := in.encode()
	if err != nil {
		return Result{Decision: Proceed, ExitCode: -1, Err: fmt.Errorf("hookrun: encode input: %w", err)}
	}

	timeout := r.Timeout
	if h.Timeout > 0 {
		timeout = time.Duration(h.Timeout) * time.Second
	}
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := buildCmd(ctx, h)
	cmd.Dir = r.Dir
	if len(r.Env) > 0 || len(h.Env) > 0 {
		cmd.Env = cmd.Environ() // the process's, with PWD set to Dir
		for _, env := range []map[string]string{r.Env, h.Env} {
			for _, k := range slices.Sorted(maps.Keys(env)) {
				cmd.Env = append(cmd.Env, k+"="+env[k])
			}
		}
	}
	cmd.Stdin = bytes.NewReader(payload)
	// Own process group: the timeout kills the whole tree.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second
	stdout := &capBuffer{limit: maxHookJSON}
	stderr := &capBuffer{limit: maxHookOutput}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	reapGroup(cmd)
	out, errOut := stdout.String(), stderr.String()
	combined := joinStreams(out[:min(len(out), maxHookOutput)], errOut)

	if runErr != nil {
		if ctx.Err() != nil {
			return Result{Decision: Proceed, ExitCode: -1, Output: combined, Err: fmt.Errorf("hookrun: hook timed out: %w", ctx.Err())}
		}
		if cmd.ProcessState == nil {
			return Result{Decision: Proceed, ExitCode: -1, Output: combined, Err: fmt.Errorf("hookrun: run hook: %w", runErr)}
		}
	}
	exit := cmd.ProcessState.ExitCode()
	switch exit {
	case 0:
		// A truncated JSON answer is an error, not text.
		if stdout.truncated && strings.HasPrefix(strings.TrimSpace(out), "{") {
			return Result{Decision: Proceed, Output: combined, ExitCode: exit,
				Err: fmt.Errorf("hookrun: hook answered with more than %d bytes; its answer is not used", maxHookJSON)}
		}
		res := parseOutput(out)
		res.Output, res.ExitCode = combined, exit
		return res
	case blockingExit:
		reason := strings.TrimSpace(errOut)
		if parsed := parseOutput(out); parsed.Reason != "" {
			reason = parsed.Reason
		}
		return Result{Decision: Deny, Reason: reason, Output: combined, ExitCode: exit}
	}
	return Result{Decision: Proceed, Output: combined, ExitCode: exit,
		Err: fmt.Errorf("hookrun: hook exited %d: %s", exit, firstLine(errOut))}
}

// blockingExit is the exit code that blocks.
const blockingExit = 2

// firstLine returns the first line of s.
func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

// reapGroup kills what remains of the hook's process group.
func reapGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		slog.Warn("hookrun: failed to reap lingering hook descendants", "err", err)
	}
}

// joinStreams joins stdout and stderr, dropping an empty side.
func joinStreams(out, errOut string) string {
	switch {
	case errOut == "":
		return out
	case out == "":
		return errOut
	default:
		return strings.TrimRight(out, "\n") + "\n" + errOut
	}
}

// buildCmd builds the exec command, honoring the authored form.
func buildCmd(ctx context.Context, h hookspec.Hook) *exec.Cmd {
	c := h.Command
	switch {
	case len(h.Args) > 0:
		// Exec form: command is the program, args its arguments.
		return exec.CommandContext(ctx, c.Parts[0], h.Args...)
	case c.Shell:
		return exec.CommandContext(ctx, "sh", "-c", strings.Join(c.Parts, " "))
	}
	return exec.CommandContext(ctx, c.Parts[0], c.Parts[1:]...)
}

// hookOutput is a cleanly exited hook's JSON answer.
type hookOutput struct {
	Continue           *bool  `json:"continue"`
	StopReason         string `json:"stopReason"`
	Decision           string `json:"decision"`
	Reason             string `json:"reason"`
	SystemMessage      string `json:"systemMessage"`
	HookSpecificOutput struct {
		PermissionDecision       string          `json:"permissionDecision"`
		PermissionDecisionReason string          `json:"permissionDecisionReason"`
		AdditionalContext        string          `json:"additionalContext"`
		UpdatedInput             json.RawMessage `json:"updatedInput"`
		UpdatedToolOutput        json.RawMessage `json:"updatedToolOutput"`
		UpdatedMCPToolOutput     json.RawMessage `json:"updatedMCPToolOutput"`
	} `json:"hookSpecificOutput"`
}

// parseOutput reads a clean run's stdout: decisions or context.
func parseOutput(out string) Result {
	trimmed := strings.TrimSpace(out)
	var ho hookOutput
	if !strings.HasPrefix(trimmed, "{") || json.Unmarshal([]byte(trimmed), &ho) != nil {
		return Result{Decision: Proceed, Context: trimmed[:min(len(trimmed), maxHookOutput)]}
	}
	res := Result{
		Decision: Proceed, Reason: ho.Reason, Context: ho.HookSpecificOutput.AdditionalContext,
		UpdatedInput: ho.HookSpecificOutput.UpdatedInput, Message: ho.SystemMessage,
		UpdatedOutput: ho.HookSpecificOutput.UpdatedToolOutput,
	}
	if ho.Continue != nil && !*ho.Continue {
		res.Stop, res.StopReason = true, ho.StopReason
	}
	switch strings.ToLower(ho.Decision) {
	case "block", "deny":
		res.Decision = Deny
	case "approve", "allow":
		res.Decision = Allow
	}
	if r := ho.HookSpecificOutput.PermissionDecisionReason; r != "" {
		res.Reason = r
	}
	switch strings.ToLower(ho.HookSpecificOutput.PermissionDecision) {
	case "deny":
		res.Decision = Deny
	case "defer":
		// A deferred call is denied, with nib's own reason.
		res.Decision, res.Reason = Deny, "the hook deferred this call, and nib cannot resume a deferred call"
	case "ask":
		res.Decision = Ask
	case "allow":
		res.Decision = Allow
	}
	if len(res.UpdatedOutput) == 0 {
		res.UpdatedOutput = ho.HookSpecificOutput.UpdatedMCPToolOutput
	}
	return res
}

// capBuffer keeps the first limit bytes of hook output.
type capBuffer struct {
	b         bytes.Buffer
	limit     int
	truncated bool
}

// Write keeps what fits and reports p fully written.
func (w *capBuffer) Write(p []byte) (int, error) {
	if rem := w.limit - w.b.Len(); rem > 0 {
		if len(p) <= rem {
			w.b.Write(p)
		} else {
			w.b.Write(p[:rem])
			w.truncated = true
		}
	} else if len(p) > 0 {
		w.truncated = true
	}
	return len(p), nil
}

// String returns the kept output, marked when some was dropped.
func (w *capBuffer) String() string {
	if w.truncated {
		return w.b.String() + fmt.Sprintf("\n[output truncated at %d bytes]", w.limit)
	}
	return w.b.String()
}
