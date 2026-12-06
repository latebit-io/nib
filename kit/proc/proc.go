// Package proc runs processes that cannot hang the caller.
package proc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// DefaultHead is the byte budget for captured output's start.
const DefaultHead = 4 * 1024

// DefaultTail is the byte budget for captured output's end.
const DefaultTail = 4 * 1024

// DefaultGraceAfterCancel is how long pipes may drain after cancellation.
const DefaultGraceAfterCancel = time.Second

// Request describes one process invocation.
type Request struct {
	// Shell is the command line passed to `sh -c`.
	Shell string

	// Dir is the working directory for the process.
	Dir string

	// Timeout caps total wall-clock duration.
	Timeout time.Duration

	// HeadCap and TailCap override the head/tail capture sizes.
	HeadCap int
	TailCap int

	// Env, when non-nil, replaces the child's inherited environment.
	Env []string
}

// DefaultTimeout is the wall-clock cap when [Request.Timeout] is zero.
const DefaultTimeout = 30 * time.Second

// Result is the outcome of a [Run] invocation.
type Result struct {
	// Output is the combined stdout and stderr captured.
	Output string

	// ExitCode is the process exit code; -1 means signalled.
	ExitCode int

	// TimedOut reports that [Request.Timeout] fired before the process exited.
	TimedOut bool

	// Cancelled reports the parent context ended, not [Request.Timeout].
	Cancelled bool

	// Duration is the wall-clock time the process ran for.
	Duration time.Duration

	// StartErr is set when the process could not start.
	StartErr error
}

// ErrEmptyCommand is [Run]'s error for an empty [Request.Shell].
var ErrEmptyCommand = errors.New("proc: empty command")

// Run executes req under ctx and captures bounded output.
func Run(ctx context.Context, req Request) Result {
	if req.Shell == "" {
		return Result{StartErr: ErrEmptyCommand}
	}
	return run(ctx, req, "sh", "-c", req.Shell)
}

// Command is a program run without a shell by [Exec].
type Command struct {
	// Name is the program, looked up in PATH.
	Name string
	Args []string
	// Dir, Timeout and Env are as in [Request].
	Dir     string
	Timeout time.Duration
	Env     []string
}

// Exec runs c as [Run] does, without a shell.
func Exec(ctx context.Context, c Command) Result {
	if c.Name == "" {
		return Result{StartErr: ErrEmptyCommand}
	}
	return run(ctx, Request{Dir: c.Dir, Timeout: c.Timeout, Env: c.Env}, c.Name, c.Args...)
}

// run starts name with args under req, capturing output.
func run(ctx context.Context, req Request, name string, args ...string) Result {
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, name, args...)
	cmd.Dir = req.Dir
	if req.Env != nil {
		cmd.Env = req.Env
	}

	// The process group is killed on cancel, descendants included.
	Group(cmd)
	cmd.Cancel = func() error { return KillGroup(cmd) }
	cmd.WaitDelay = DefaultGraceAfterCancel

	htw := NewHeadTailWriter(req.HeadCap, req.TailCap)
	cmd.Stdout = htw
	cmd.Stderr = htw

	start := time.Now()
	runErr := cmd.Run()
	elapsed := time.Since(start)

	out := htw.String()

	res := Result{Output: out, Duration: elapsed}

	switch {
	// A parent ctx that ended reports Cancelled, checked first.
	case ctx.Err() != nil:
		res.Cancelled = true
		res.ExitCode = -1
	case errors.Is(cmdCtx.Err(), context.DeadlineExceeded):
		res.TimedOut = true
		res.ExitCode = -1
	case errors.Is(runErr, exec.ErrWaitDelay):
		// Descendants still holding the pipes are killed.
		if err := KillGroup(cmd); err != nil {
			slog.Warn("proc: failed to reap lingering descendants after WaitDelay",
				"err", err, "duration", elapsed)
		}
		// The warning logs the duration, never `req.Shell`.
		slog.Warn("proc: WaitDelay expired with pipes still open after clean exit",
			"duration", elapsed)
		res.ExitCode = 0
	case runErr != nil:
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.StartErr = fmt.Errorf("proc: %w", runErr)
		}
	}

	return res
}

// HeadTailWriter keeps a stream's first and last bytes.
type HeadTailWriter struct {
	mu       sync.Mutex
	head     []byte
	headCap  int
	tail     []byte
	tailCap  int
	tailPos  int
	tailFull bool
	total    int
}

// NewHeadTailWriter returns a writer keeping headCap and tailCap bytes.
func NewHeadTailWriter(headCap, tailCap int) *HeadTailWriter {
	if headCap <= 0 {
		headCap = DefaultHead
	}
	if tailCap <= 0 {
		tailCap = DefaultTail
	}
	return &HeadTailWriter{
		head:    make([]byte, 0, headCap),
		headCap: headCap,
		tail:    make([]byte, tailCap),
		tailCap: tailCap,
	}
}

// Write implements [io.Writer], always returning len(p), nil.
func (w *HeadTailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	n := len(p)
	w.total += n

	if len(w.head) < w.headCap {
		room := w.headCap - len(w.head)
		if room >= len(p) {
			w.head = append(w.head, p...)
			return n, nil
		}
		w.head = append(w.head, p[:room]...)
		p = p[room:]
	}

	for len(p) > 0 {
		chunk := min(w.tailCap-w.tailPos, len(p))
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

// String returns the captured output.
func (w *HeadTailWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()

	headStr := string(w.head)
	if w.total <= w.headCap {
		return headStr
	}

	var tailStr string
	if w.tailFull {
		tailStr = string(w.tail[w.tailPos:]) + string(w.tail[:w.tailPos])
	} else {
		tailStr = string(w.tail[:w.tailPos])
	}

	dropped := w.total - len(w.head) - len(tailStr)
	if dropped <= 0 {
		return headStr + tailStr
	}
	return fmt.Sprintf(
		"%s\n\n[... %d bytes collapsed — showing first %d and last %d bytes ...]\n\n%s",
		headStr, dropped, len(w.head), len(tailStr), tailStr,
	)
}

// Group puts cmd in its own process group.
func Group(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// KillGroup kills the process group that [Group] gave cmd.
func KillGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
