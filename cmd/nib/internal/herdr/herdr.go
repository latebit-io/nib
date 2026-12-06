// Package herdr shows nib's state in Herdr: in a Herdr Core terminal (the
// desktop app's) by the escape sequence its programs write, in the older
// multiplexer's pane through its command line; elsewhere, nothing.
package herdr

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/presence"
)

const (
	// source names this integration to Herdr; it must stay the same.
	source = "nib"
	// agent is the name Herdr shows for the pane.
	agent = "nib"
	// maxOutput bounds what of Herdr's output an error carries.
	maxOutput = 200
	// ownerEnv names the process that reports for the pane. Its shell
	// passes it on, so a nib started there leaves the pane to it.
	ownerEnv = "NIB_HERDR_OWNER"
)

// states are the multiplexer's names for the states it shows; it has no
// done, so a finished turn is idle.
var states = map[presence.State]string{
	presence.Idle:    "idle",
	presence.Done:    "idle",
	presence.Working: "working",
	presence.Blocked: "blocked",
}

// Spec returns the herdr extension. It is on by default: outside Herdr
// it adds nothing.
func Spec() extension.Spec {
	return extension.Spec{
		Name:        "herdr",
		Description: "Shows whether nib is working, blocked or idle in Herdr.",
		Default:     true,
		New:         open,
	}
}

// here is what the sessions of this process show in Herdr: the
// environment picks one place for all of them.
var here = newSessions()

// open brings the reporter for where in Herdr nib runs, from what Herdr
// sets there; outside Herdr, or inside a nib that reports for it, nothing.
func open(context.Context, extension.Env) (extension.Extension, error) {
	bin, pane := os.Getenv("HERDR_BIN_PATH"), os.Getenv("HERDR_PANE_ID")
	var r presence.Reporter
	switch {
	// Herdr Core sets none of these, so with both the multiplexer runs
	// inside its terminal, and nib's tty is the multiplexer's pane.
	case os.Getenv("HERDR_ENV") == "1" && bin != "" && pane != "":
		r = &reporter{bin: bin, pane: pane, in: here}
	// Windows has no /dev/tty for the terminal's escape sequences.
	case os.Getenv("HC_TERMINAL_ID") != "" && runtime.GOOS != "windows":
		r = &terminal{path: tty, in: here}
	default:
		return extension.Extension{}, nil
	}
	self := strconv.Itoa(os.Getpid())
	if owner := os.Getenv(ownerEnv); owner != "" && owner != self {
		return extension.Extension{}, nil
	}
	if err := os.Setenv(ownerEnv, self); err != nil {
		return extension.Extension{}, fmt.Errorf("herdr: %w", err)
	}
	return extension.Extension{Reporter: r}, nil
}

// sessions is what the sessions of one process show in their pane or
// terminal. Herdr keeps one state for it: it shows the one that needs the
// person soonest, and is released once the last session leaves.
type sessions struct {
	mu    sync.Mutex
	seq   int64  // the last sequence number sent: Herdr ignores a lower one
	n     uint64 // counts what the sessions say
	said  map[presence.Reporter]said
	shown presence.Status
}

// said is a session's status, numbered: of two equally pressing, the
// later one shows.
type said struct {
	s presence.Status
	n uint64
}

func newSessions() *sessions { return &sessions{said: map[presence.Reporter]said{}} }

// record keeps r's status and returns what should show now. Under the lock.
func (in *sessions) record(r presence.Reporter, s presence.Status) presence.Status {
	in.n++
	in.said[r] = said{s: s, n: in.n}
	return in.top()
}

// leave forgets r and returns what should show now, zero once nobody is
// left; ok is false when r never said anything. Under the lock.
func (in *sessions) leave(r presence.Reporter) (top presence.Status, ok bool) {
	if _, ok := in.said[r]; !ok {
		return presence.Status{}, false
	}
	delete(in.said, r)
	return in.top(), true
}

// reporter runs Herdr's command line for one session in a pane.
type reporter struct {
	bin, pane string
	in        *sessions
}

// Report implements [presence.Reporter]. The call ends with ctx.
func (r *reporter) Report(ctx context.Context, s presence.Status) error {
	if _, ok := states[s.State]; !ok {
		return fmt.Errorf("herdr: no state for %v", s.State)
	}
	args, seq := r.say(s)
	if args == nil {
		return nil
	}
	cmd := exec.CommandContext(ctx, r.bin, args...)
	// Once ctx ends the call is killed; a child it left holding the output
	// would otherwise keep Wait from returning, and the session with it.
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.unshow(seq)
		out = bytes.TrimSpace(out)
		if len(out) > maxOutput {
			out = out[:maxOutput]
		}
		return fmt.Errorf("herdr report-agent: %w: %s", err, strings.ToValidUTF8(string(out), ""))
	}
	return nil
}

// Release implements [presence.Reporter]: the pane shows the other
// sessions, or is released with the last. It does not wait for Herdr,
// which may hang, as nib is leaving; Herdr clears a pane once nib quits.
func (r *reporter) Release() error {
	args, seq := r.leave()
	if args == nil {
		return nil
	}
	cmd := exec.Command(r.bin, args...)
	if err := cmd.Start(); err != nil {
		r.unshow(seq)
		return fmt.Errorf("herdr %s: %w", args[1], err)
	}
	go func() {
		if err := cmd.Wait(); err != nil {
			r.unshow(seq)
			slog.Debug("herdr: "+args[1], "err", err)
		}
	}()
	return nil
}

// say records r's status and returns the call showing what the pane
// should now, and its number; nil when it shows that already.
func (r *reporter) say(s presence.Status) ([]string, int64) {
	r.in.mu.Lock()
	defer r.in.mu.Unlock()
	if top := r.in.record(r, s); top != r.in.shown {
		return r.show(top), r.in.seq
	}
	return nil, 0
}

// leave forgets r and returns the call showing what the pane should now,
// the other sessions' status or none, and its number. Nil when r never
// said anything.
func (r *reporter) leave() ([]string, int64) {
	r.in.mu.Lock()
	defer r.in.mu.Unlock()
	top, ok := r.in.leave(r)
	switch {
	case !ok:
		return nil, 0
	case top.State == 0:
		r.in.shown = presence.Status{}
		return r.args("release-agent"), r.in.seq
	}
	// Even if unchanged: the call that showed it may have been killed
	// with r's session.
	return r.show(top), r.in.seq
}

// unshow forgets what the failed call numbered seq showed, so the next
// report sends it again; not once a newer call is made, as Herdr keeps
// that one.
func (r *reporter) unshow(seq int64) {
	r.in.mu.Lock()
	defer r.in.mu.Unlock()
	if r.in.seq == seq {
		r.in.shown = presence.Status{}
	}
}

// show records s as shown, until its call fails, and returns that call.
// Under the lock, as args numbers it.
func (r *reporter) show(s presence.Status) []string {
	r.in.shown = s
	extra := []string{"--state", states[s.State]}
	if s.Message != "" {
		extra = append(extra, "--message", s.Message)
	}
	return r.args("report-agent", extra...)
}

// args are those of `pane <verb>` for the pane, with extra, numbered by
// the time in milliseconds (rising across restarts), never one sent.
// Under the lock, so Herdr keeps the newest of calls that race.
func (r *reporter) args(verb string, extra ...string) []string {
	r.in.seq = max(r.in.seq+1, time.Now().UnixMilli())
	args := append([]string{"pane", verb, r.pane, "--source", source, "--agent", agent}, extra...)
	return append(args, "--seq", strconv.FormatInt(r.in.seq, 10))
}

// top is the status that needs the person soonest, of equals the latest
// said. Under the lock.
func (in *sessions) top() presence.Status {
	var best said
	for _, x := range in.said {
		if x.s.State > best.s.State || x.s.State == best.s.State && x.n > best.n {
			best = x
		}
	}
	return best.s
}
