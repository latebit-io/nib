// Package herdr shows nib's state in its pane of Herdr, the terminal
// multiplexer: an extension that reports through Herdr's command line.
// Outside a Herdr pane it does nothing.
package herdr

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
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

// states are Herdr's names for the states it shows.
var states = map[presence.State]string{
	presence.Idle:    "idle",
	presence.Working: "working",
	presence.Blocked: "blocked",
}

// Spec returns the herdr extension. It is on by default: outside a
// Herdr pane it adds nothing.
func Spec() extension.Spec {
	return extension.Spec{
		Name:        "herdr",
		Description: "Shows whether nib is working, blocked or idle in its Herdr pane.",
		Default:     true,
		New:         open,
	}
}

// open brings the reporter for the pane nib runs in, from what Herdr sets
// in it; outside Herdr, or inside a nib that reports for it, nothing.
func open(context.Context, extension.Env) (extension.Extension, error) {
	bin, pane := os.Getenv("HERDR_BIN_PATH"), os.Getenv("HERDR_PANE_ID")
	if os.Getenv("HERDR_ENV") != "1" || bin == "" || pane == "" {
		return extension.Extension{}, nil
	}
	self := strconv.Itoa(os.Getpid())
	if owner := os.Getenv(ownerEnv); owner != "" && owner != self {
		return extension.Extension{}, nil
	}
	if err := os.Setenv(ownerEnv, self); err != nil {
		return extension.Extension{}, fmt.Errorf("herdr: %w", err)
	}
	return extension.Extension{Reporter: &reporter{bin: bin, pane: pane}}, nil
}

// reporter runs Herdr's command line for one pane.
type reporter struct {
	bin, pane string
}

// Report implements [presence.Reporter]. The call ends with ctx.
func (r *reporter) Report(ctx context.Context, s presence.Status) error {
	state, ok := states[s.State]
	if !ok {
		return fmt.Errorf("herdr: no state for %v", s.State)
	}
	extra := []string{"--state", state}
	if s.Message != "" {
		extra = append(extra, "--message", s.Message)
	}
	cmd := exec.CommandContext(ctx, r.bin, r.args("report-agent", extra...)...)
	// Once ctx ends the call is killed; a child it left holding the output
	// would otherwise keep Wait from returning, and the session with it.
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		out = bytes.TrimSpace(out)
		if len(out) > maxOutput {
			out = out[:maxOutput]
		}
		return fmt.Errorf("herdr report-agent: %w: %s", err, strings.ToValidUTF8(string(out), ""))
	}
	return nil
}

// Release implements [presence.Reporter]. It does not wait for Herdr,
// which may hang, as nib is leaving: the call finishes on its own, and
// Herdr clears a pane by itself once nib has quit.
func (r *reporter) Release() error {
	cmd := exec.Command(r.bin, r.args("release-agent")...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("herdr release-agent: %w", err)
	}
	go func() {
		if err := cmd.Wait(); err != nil {
			slog.Debug("herdr: release-agent", "err", err)
		}
	}()
	return nil
}

// args are those of `pane <verb>` for the pane, with extra, numbered.
func (r *reporter) args(verb string, extra ...string) []string {
	args := append([]string{"pane", verb, r.pane, "--source", source, "--agent", agent}, extra...)
	return append(args, "--seq", next())
}

// seq is the last sequence number sent, shared by every session of
// the process: Herdr ignores a report numbered lower than one before.
var seq struct {
	sync.Mutex
	last int64
}

// next returns the next sequence number: the time in milliseconds, so it
// keeps rising when nib restarts, and never one already sent.
func next() string {
	seq.Lock()
	defer seq.Unlock()
	seq.last = max(seq.last+1, time.Now().UnixMilli())
	return strconv.FormatInt(seq.last, 10)
}
