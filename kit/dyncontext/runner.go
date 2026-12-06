package dyncontext

import (
	"context"
	"fmt"
	"time"

	"github.com/latebit-io/nib/kit/proc"
)

// defaultRunTimeout bounds a single dynamic-context command.
const defaultRunTimeout = 30 * time.Second

// maxRunOutput caps inlined command output, keeping head and tail.
const (
	maxRunOutput = 64 << 10 // 64 KiB
	maxRunTail   = 8 << 10  // last 8 KiB kept when output exceeds the cap
)

// ShellRunner runs a granted command with `sh -c`.
type ShellRunner struct {
	timeout time.Duration
}

// NewShellRunner returns a ShellRunner with the given per-command timeout.
func NewShellRunner(timeout time.Duration) ShellRunner {
	if timeout <= 0 {
		timeout = defaultRunTimeout
	}
	return ShellRunner{timeout: timeout}
}

// Run executes command and returns its combined stdout+stderr.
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
