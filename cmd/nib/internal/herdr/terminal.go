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

// tty is the terminal nib runs in.
const tty = "/dev/tty"

// codes are Herdr Core's names for the states it shows.
var codes = map[presence.State]string{
	presence.Idle:    "idle",
	presence.Done:    "done",
	presence.Working: "working",
	presence.Blocked: "blocked",
}

// kinds maps each question to Herdr Core's name.
var kinds = map[presence.Question]string{
	presence.Permission: "permission",
	presence.Input:      "question",
}

// terminal reports one session as OSC 7501 escape sequences.
type terminal struct {
	path string
	in   *sessions
}

// Report implements [presence.Reporter]; it blocks on a stalled terminal.
func (r *terminal) Report(_ context.Context, s presence.Status) error {
	if _, ok := codes[s.State]; !ok {
		return fmt.Errorf("herdr: no state for %v", s.State)
	}
	r.in.mu.Lock()
	defer r.in.mu.Unlock()
	return r.show(r.in.record(r, s))
}

// Release implements [presence.Reporter]; the last session clears the terminal.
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

// show writes s unless the terminal shows it already.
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

// osc renders s as OSC 7501 fields, message base64.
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
