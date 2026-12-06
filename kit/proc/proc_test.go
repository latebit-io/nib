package proc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRunSuccess checks a normal command exits 0 with output.
func TestRunSuccess(t *testing.T) {
	t.Parallel()

	res := Run(context.Background(), Request{Shell: "printf hello"})
	if res.StartErr != nil {
		t.Fatalf("StartErr = %v, want nil", res.StartErr)
	}
	if res.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want 0", res.ExitCode)
	}
	if res.Output != "hello" {
		t.Errorf("Output = %q, want %q", res.Output, "hello")
	}
	if res.TimedOut {
		t.Errorf("TimedOut = true, want false")
	}
	if res.Duration <= 0 {
		t.Errorf("Duration = %v, want > 0", res.Duration)
	}
}

// TestRunNonzeroExit verifies a non-zero exit code is preserved.
func TestRunNonzeroExit(t *testing.T) {
	t.Parallel()

	res := Run(context.Background(), Request{Shell: "exit 7"})
	if res.StartErr != nil {
		t.Fatalf("StartErr = %v, want nil", res.StartErr)
	}
	if res.ExitCode != 7 {
		t.Errorf("ExitCode = %d, want 7", res.ExitCode)
	}
}

// TestRunTimeout checks a timeout kills the process group.
func TestRunTimeout(t *testing.T) {
	t.Parallel()

	res := Run(context.Background(), Request{
		Shell:   "sleep 10",
		Timeout: 100 * time.Millisecond,
	})
	if !res.TimedOut {
		t.Errorf("TimedOut = false, want true; res=%+v", res)
	}
	if res.ExitCode != -1 {
		t.Errorf("ExitCode = %d, want -1 on timeout", res.ExitCode)
	}
	if res.Duration > time.Second {
		t.Errorf("Duration = %v, want < 1s — process group not killed?", res.Duration)
	}
}

// TestRunCancelled checks parent-context cancellation reports Cancelled, not TimedOut.
func TestRunCancelled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	res := Run(ctx, Request{Shell: "sleep 10"})
	if res.TimedOut {
		t.Errorf("TimedOut = true, want false on cancel")
	}
	if !res.Cancelled {
		t.Errorf("Cancelled = false, want true")
	}
}

// TestRunEmptyCommand verifies the sentinel error path.
func TestRunEmptyCommand(t *testing.T) {
	t.Parallel()

	res := Run(context.Background(), Request{Shell: ""})
	if res.StartErr != ErrEmptyCommand {
		t.Errorf("StartErr = %v, want ErrEmptyCommand", res.StartErr)
	}
}

// TestHeadTailNoTruncation verifies output below HeadCap is returned
// verbatim.
func TestHeadTailNoTruncation(t *testing.T) {
	t.Parallel()

	w := NewHeadTailWriter(100, 100)
	if _, err := w.Write([]byte("hello world")); err != nil {
		t.Fatal(err)
	}
	if got := w.String(); got != "hello world" {
		t.Errorf("String() = %q, want %q", got, "hello world")
	}
}

// TestHeadTailTruncation checks truncation keeps head, marker and tail.
func TestHeadTailTruncation(t *testing.T) {
	t.Parallel()

	w := NewHeadTailWriter(10, 10)
	// 30 bytes: distinct head, middle and tail.
	head := "AAAAAAAAAA" // 10 A's
	mid := "BBBBBBBBBB"  // 10 B's (will be discarded)
	tail := "CCCCCCCCCC" // 10 C's
	all := []byte(head + mid + tail)
	if _, err := w.Write(all); err != nil {
		t.Fatal(err)
	}

	got := w.String()
	if !strings.HasPrefix(got, head) {
		t.Errorf("output does not start with head; got %q", got)
	}
	if !strings.HasSuffix(got, tail) {
		t.Errorf("output does not end with tail; got %q", got)
	}
	if !strings.Contains(got, "10 bytes collapsed") {
		t.Errorf("output missing collapse marker; got %q", got)
	}
}

// TestRunParentDeadlineSurfacesAsCancelled checks a parent deadline reports Cancelled, not TimedOut.
func TestRunParentDeadlineSurfacesAsCancelled(t *testing.T) {
	t.Parallel()

	parent, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	res := Run(parent, Request{
		Shell:   "sleep 10",
		Timeout: 30 * time.Second, // far longer than the parent deadline
	})

	if !res.Cancelled {
		t.Errorf("Cancelled = false, want true (parent deadline must surface as Cancelled, not TimedOut)")
	}
	if res.TimedOut {
		t.Errorf("TimedOut = true, want false (Request.Timeout did not fire)")
	}
	if res.ExitCode != -1 {
		t.Errorf("ExitCode = %d, want -1", res.ExitCode)
	}
}

// TestRunWaitDelayBackgroundedChildSucceeds checks a clean exit with ErrWaitDelay succeeds.
func TestRunWaitDelayBackgroundedChildSucceeds(t *testing.T) {
	t.Parallel()

	// The shell exits; a backgrounded sleep holds the pipe.
	res := Run(context.Background(), Request{
		Shell:   "( sleep 5 ) & printf done",
		Timeout: 10 * time.Second,
	})
	if res.StartErr != nil {
		t.Fatalf("StartErr = %v, want nil (ErrWaitDelay must not surface as StartErr)", res.StartErr)
	}
	if res.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want 0 (process exited successfully despite pipe linger)", res.ExitCode)
	}
	if res.TimedOut {
		t.Errorf("TimedOut = true, want false (timeout was 10s, command exits in <1s)")
	}
}

// TestRunWaitDelayReapsDescendants checks ErrWaitDelay kills a backgrounded pipe-holding child.
func TestRunWaitDelayReapsDescendants(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	sentinel := filepath.Join(dir, "lingered.txt")

	// The descendant touches lingered.txt after 2s unless reaped.
	res := Run(context.Background(), Request{
		Shell:   "( sleep 2; touch lingered.txt ) & printf done",
		Dir:     dir,
		Timeout: 10 * time.Second,
	})
	if res.StartErr != nil {
		t.Fatalf("StartErr = %v", res.StartErr)
	}

	// Waits out the descendant's sleep before checking the sentinel.
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(sentinel); err == nil {
		t.Errorf("sentinel %q exists — backgrounded descendant survived ErrWaitDelay reaping", sentinel)
	} else if !os.IsNotExist(err) {
		t.Fatalf("stat sentinel: %v", err)
	}
}

// TestNewHeadTailWriterDefaultsZeroAndNegative checks zero or negative caps become the defaults.
func TestNewHeadTailWriterDefaultsZeroAndNegative(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name             string
		headCap, tailCap int
	}{
		{"both zero", 0, 0},
		{"both negative", -100, -50},
		{"head zero only", 0, 100},
		{"tail negative only", 100, -1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := NewHeadTailWriter(tc.headCap, tc.tailCap)
			// Write must return promptly and String() must be non-empty.
			done := make(chan struct{})
			go func() {
				defer close(done)
				if _, err := w.Write([]byte("hello world")); err != nil {
					t.Error(err)
				}
			}()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatalf("Write spun forever or blocked — caps did not default to positive values")
			}
			if w.String() == "" {
				t.Errorf("String() empty after write; defaulted caps should hold output")
			}
		})
	}
}

// TestRunDefaultsHeadTailViaWriter checks zero HeadCap/TailCap still produces output.
func TestRunDefaultsHeadTailViaWriter(t *testing.T) {
	t.Parallel()

	res := Run(context.Background(), Request{
		Shell: "printf hello",
		// HeadCap and TailCap left zero default to DefaultHead/DefaultTail.
	})
	if res.StartErr != nil {
		t.Fatalf("StartErr = %v", res.StartErr)
	}
	if res.Output != "hello" {
		t.Errorf("Output = %q, want %q", res.Output, "hello")
	}
}

// TestRunDirRespected verifies the working directory is honoured.
func TestRunDirRespected(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	res := Run(context.Background(), Request{
		Shell: "pwd",
		Dir:   dir,
	})
	if res.StartErr != nil {
		t.Fatalf("StartErr = %v", res.StartErr)
	}
	// Matches dir with or without the /private prefix.
	if !strings.HasSuffix(strings.TrimSpace(res.Output), strings.TrimPrefix(dir, "/private")) &&
		!strings.HasSuffix(strings.TrimSpace(res.Output), dir) {
		t.Errorf("pwd = %q, expected suffix %q", res.Output, dir)
	}
}

// TestExec_NoShell checks arguments reach the program unparsed.
func TestExec_NoShell(t *testing.T) {
	res := Exec(context.Background(), Command{Name: "echo", Args: []string{"a; echo b", "$HOME"}})
	if res.StartErr != nil || res.ExitCode != 0 || res.Output != "a; echo b $HOME\n" {
		t.Errorf("Exec = %+v; want the arguments printed literally", res)
	}
	if res := Exec(context.Background(), Command{}); !errors.Is(res.StartErr, ErrEmptyCommand) {
		t.Errorf("empty command: %+v", res)
	}
}
