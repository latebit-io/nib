package herdr

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/latebit-io/nib/kit/presence"
)

// tty is the terminal nib runs in. Under `nib acp` stdout is the
// editor's pipe, but the editor's terminal is still this one.
const tty = "/dev/tty"

// codes are Herdr Core's names for the states it shows.
var codes = map[presence.State]string{
	presence.Idle:    "idle",
	presence.Done:    "done",
	presence.Working: "working",
	presence.Blocked: "blocked",
}

// kinds are Herdr Core's names for what a blocked program waits on.
var kinds = map[presence.Question]string{
	presence.Permission: "permission",
	presence.Input:      "question",
}

// terminal reports one session to the Herdr Core terminal nib runs in, by
// the escape sequence its programs write (OSC 7501), as Claude Code does.
type terminal struct {
	path string
	in   *sessions
}

// Report implements [presence.Reporter], under the lock so records keep
// their order. It waits for a terminal that stops reading, as nib's own
// output there does: macOS cannot cancel a write to /dev/tty.
func (r *terminal) Report(_ context.Context, s presence.Status) error {
	if _, ok := codes[s.State]; !ok {
		return fmt.Errorf("herdr: no state for %v", s.State)
	}
	r.in.mu.Lock()
	defer r.in.mu.Unlock()
	return r.show(r.in.record(r, s))
}

// Release implements [presence.Reporter]: the terminal shows the other
// sessions, or is cleared with the last.
func (r *terminal) Release() error {
	r.in.mu.Lock()
	defer r.in.mu.Unlock()
	switch top, ok := r.in.leave(r); {
	case !ok:
		return nil
	case top.State == 0:
		r.in.shown = presence.Status{}
		return r.write("state=clear")
	default:
		return r.show(top)
	}
}

// show writes s unless the terminal shows it already, taking it as shown
// once written: a failed write is tried again by the next report.
func (r *terminal) show(s presence.Status) error {
	if s == r.in.shown {
		return nil
	}
	if err := r.write(osc(s)); err != nil {
		r.in.shown = presence.Status{}
		return err
	}
	r.in.shown = s
	return nil
}

// write sends one OSC 7501 record to the terminal.
func (r *terminal) write(fields string) error {
	f, err := os.OpenFile(r.path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return fmt.Errorf("herdr: %w", err)
	}
	_, err = f.WriteString("\x1b]7501;" + fields + "\a")
	if err = errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("herdr: %w", err)
	}
	return nil
}

// osc is s as the fields of an OSC 7501 record; the message is base64,
// safe in an escape sequence.
func osc(s presence.Status) string {
	fields := []string{"state=" + codes[s.State], "app=" + agent}
	if kind, ok := kinds[s.Question]; ok {
		fields = append(fields, "kind="+kind)
	}
	if s.Message != "" {
		fields = append(fields, "msg="+base64.StdEncoding.EncodeToString([]byte(s.Message)))
	}
	return strings.Join(fields, ":")
}
