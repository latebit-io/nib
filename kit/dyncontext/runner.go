package dyncontext

import (
	"context"
	"fmt"
	"time"

	"github.com/latebit-io/nib/kit/proc"
)

// defaultRunTimeout bounds a single dynamic-context command so a hung
// directive cannot stall skill invocation indefinitely.
const defaultRunTimeout = 30 * time.Second

// maxRunOutput caps how much command output is inlined into the prompt.
// Dynamic-context output is fed straight into the LLM context, so it must
// have an explicit upper bound — a noisy command would otherwise exhaust
// memory or blow up the prompt long before the timeout helps. The cap is
// split into a head and tail so a long command still shows its ending
// (errors, summaries) rather than only its start.
const (
	maxRunOutput = 64 << 10 // 64 KiB
	maxRunTail   = 8 << 10  // last 8 KiB kept when output exceeds the cap
)

// ShellRunner runs a command the skill's grants allow with `sh -c`, in its
// own process group and killed at the timeout ([proc.Run]). An agent with a
// shell gate replaces it with its bash tool (kit.ShellBinder). See [NewShellRunner].
type ShellRunner struct {
	timeout time.Duration
}

// NewShellRunner returns a ShellRunner with the given per-command
// timeout; a non-positive timeout uses [defaultRunTimeout].
func NewShellRunner(timeout time.Duration) ShellRunner {
	if timeout <= 0 {
		timeout = defaultRunTimeout
	}
	return ShellRunner{timeout: timeout}
}

// Run implements [Runner], executing command under a timeout and
// returning its combined stdout+stderr, capped at [maxRunOutput].
// A zero-value ShellRunner (not built via [NewShellRunner]) still gets
// [defaultRunTimeout] rather than an instantly-firing deadline.
func (r ShellRunner) Run(ctx context.Context, command string) (string, error) {
	timeout := r.timeout
	if timeout <= 0 {
		timeout = defaultRunTimeout
	}
	res := proc.Run(ctx, proc.Request{
		Shell:   command,
		Timeout: timeout,
		HeadCap: maxRunOutput - maxRunTail,
		TailCap: maxRunTail,
	})
	switch {
	case res.StartErr != nil:
		return res.Output, res.StartErr
	case res.Cancelled:
		return res.Output, ctx.Err()
	case res.TimedOut:
		return res.Output, fmt.Errorf("timed out after %s", timeout)
	case res.ExitCode != 0:
		return res.Output, fmt.Errorf("exit status %d", res.ExitCode)
	}
	return res.Output, nil
}
