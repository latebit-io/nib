//go:build unix

package herdr

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/latebit-io/nib/kit/presence"
)

// fakeHerdr is a Herdr command line that sends its arguments, one call a
// line, to the channel returned, and fails when asked to.
func fakeHerdr(t *testing.T, fail bool) (bin string, calls <-chan string) {
	t.Helper()
	dir := t.TempDir()
	bin, fifo := filepath.Join(dir, "herdr"), filepath.Join(dir, "calls")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 16)
	go func() {
		f, err := os.Open(fifo) // waits for the writer below
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = f.Close() }() // read only: nothing to flush
		for s := bufio.NewScanner(f); s.Scan(); {
			lines <- s.Text()
		}
	}()
	// Held open so the reader sees no end between calls; closing it at
	// cleanup ends the reader.
	w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() }) // nothing was written through it
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > '" + fifo + "'\n"
	if fail {
		script += "echo 'no such pane' >&2\nexit 1\n"
	}
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, lines
}

// pane is how each call names the pane, the source and the agent.
const pane = "p7 --source nib --agent nib"

// expecter returns what checks the next call is want, numbered above
// the one before.
func expecter(t *testing.T, calls <-chan string) (expect func(want string)) {
	var last int64
	return func(want string) {
		t.Helper()
		line := <-calls
		head, n, _ := strings.Cut(line, " --seq ")
		seq, err := strconv.ParseInt(n, 10, 64)
		if head != want || err != nil || seq <= last {
			t.Errorf("call = %q; want %q numbered above %d", line, want, last)
		}
		last = seq
	}
}

// TestReporter: each state is one call naming the pane, the source and
// a rising number; a block says why; release clears the pane.
func TestReporter(t *testing.T) {
	bin, calls := fakeHerdr(t, false)
	r := &reporter{bin: bin, pane: "p7", in: newSessions()}
	ctx := context.Background()
	expect := expecter(t, calls)
	for _, c := range []struct {
		s    presence.Status
		want string
	}{
		{presence.Status{State: presence.Working}, "pane report-agent " + pane + " --state working"},
		{presence.Status{State: presence.Blocked, Message: "nib needs your permission to use bash"}, "pane report-agent " + pane + " --state blocked --message nib needs your permission to use bash"},
		{presence.Status{State: presence.Idle}, "pane report-agent " + pane + " --state idle"},
	} {
		if err := r.Report(ctx, c.s); err != nil {
			t.Fatal(err)
		}
		expect(c.want)
	}
	if err := r.Release(); err != nil {
		t.Fatal(err)
	}
	expect("pane release-agent " + pane)
	if r.Report(ctx, presence.Status{}) == nil {
		t.Error("a status with no state was sent; want it refused")
	}
}

// TestReporter_Sessions: sessions of one process share the pane, which
// shows the one needing the person soonest; one leaving hands the pane
// to the rest, the last releases it.
func TestReporter_Sessions(t *testing.T) {
	bin, calls := fakeHerdr(t, false)
	in := newSessions()
	a, b := &reporter{bin: bin, pane: "p7", in: in}, &reporter{bin: bin, pane: "p7", in: in}
	ctx := context.Background()
	expect := expecter(t, calls)
	say := func(r *reporter, s presence.Status) {
		t.Helper()
		if err := r.Report(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	say(a, presence.Status{State: presence.Working})
	expect("pane report-agent " + pane + " --state working")
	say(b, presence.Status{State: presence.Idle}) // the pane stays working
	say(b, presence.Status{State: presence.Blocked, Message: "approve bash"})
	expect("pane report-agent " + pane + " --state blocked --message approve bash")
	say(a, presence.Status{State: presence.Idle}) // b still blocks
	if err := b.Release(); err != nil {
		t.Fatal(err)
	}
	expect("pane report-agent " + pane + " --state idle")
	if err := a.Release(); err != nil {
		t.Fatal(err)
	}
	expect("pane release-agent " + pane)
	if err := a.Release(); err != nil {
		t.Error(err)
	}
	select {
	case line := <-calls:
		t.Errorf("released twice: %q", line)
	default:
	}
}

// TestReporter_Retry: a status whose call failed is not taken as shown:
// the next session to report it sends it again.
func TestReporter_Retry(t *testing.T) {
	broken, _ := fakeHerdr(t, true)
	bin, calls := fakeHerdr(t, false)
	in := newSessions()
	a, b := &reporter{bin: broken, pane: "p7", in: in}, &reporter{bin: bin, pane: "p7", in: in}
	ctx := context.Background()
	working := presence.Status{State: presence.Working}
	if a.Report(ctx, working) == nil {
		t.Fatal("broken Herdr: no error")
	}
	if in.shown != (presence.Status{}) {
		t.Fatalf("after a failed call, shown = %+v; want nothing", in.shown)
	}
	if err := b.Report(ctx, working); err != nil {
		t.Fatal(err)
	}
	expecter(t, calls)("pane report-agent " + pane + " --state working")
}

// TestReporter_Fails: a failed call is an error carrying what Herdr said.
func TestReporter_Fails(t *testing.T) {
	bin, _ := fakeHerdr(t, true)
	err := (&reporter{bin: bin, pane: "p7", in: newSessions()}).Report(context.Background(), presence.Status{State: presence.Idle})
	if err == nil || !strings.Contains(err.Error(), "no such pane") {
		t.Errorf("err = %v; want Herdr's words", err)
	}
}
