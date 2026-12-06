package herdr

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"testing"

	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/presence"
)

// multiplexerEnv is what the multiplexer sets in its panes.
var multiplexerEnv = map[string]string{"HERDR_ENV": "1", "HERDR_BIN_PATH": "/bin/herdr", "HERDR_PANE_ID": "p7"}

// inHerdr sets the multiplexer's variables, and Herdr Core's terminal id
// when not empty, with no nib reporting yet.
func inHerdr(t *testing.T, terminalID string) {
	t.Helper()
	for k, v := range multiplexerEnv {
		t.Setenv(k, v)
	}
	t.Setenv("HC_TERMINAL_ID", terminalID)
	t.Setenv(ownerEnv, "")
}

// TestOpen: in a Herdr pane it can name, the extension brings the pane's
// reporter and marks this process as the one reporting; without any one
// of Herdr's variables, nothing.
func TestOpen(t *testing.T) {
	inHerdr(t, "")
	ext, err := open(context.Background(), extension.Env{})
	if r, ok := ext.Reporter.(*reporter); err != nil || !ok || r.bin != "/bin/herdr" || r.pane != "p7" || r.in != here {
		t.Errorf("in Herdr: %+v, %v; want the pane's reporter", ext, err)
	}
	if got := os.Getenv(ownerEnv); got != strconv.Itoa(os.Getpid()) {
		t.Errorf("%s = %q; want this process", ownerEnv, got)
	}
	// Another session of this process reports too.
	if ext, err := open(context.Background(), extension.Env{}); err != nil || ext.Reporter == nil {
		t.Errorf("second session: %+v, %v; want the pane's reporter", ext, err)
	}
	for drop := range multiplexerEnv {
		t.Run("without "+drop, func(t *testing.T) {
			t.Setenv(drop, "")
			if ext, err := open(context.Background(), extension.Env{}); err != nil || ext.Reporter != nil {
				t.Errorf("%+v, %v; want nothing", ext, err)
			}
		})
	}
}

// TestUnshow: a failed call is forgotten only while it is the newest; one
// a newer call overtook leaves that call's status shown.
func TestUnshow(t *testing.T) {
	in := newSessions()
	a, b := &reporter{pane: "p7", in: in}, &reporter{pane: "p7", in: in}
	_, older := a.say(presence.Status{State: presence.Working})
	blocked := presence.Status{State: presence.Blocked, Message: "approve bash"}
	_, newer := b.say(blocked)
	a.unshow(older)
	if in.shown != blocked {
		t.Errorf("after the older call failed, shown = %+v; want %+v", in.shown, blocked)
	}
	b.unshow(newer)
	if in.shown != (presence.Status{}) {
		t.Errorf("after the newest call failed, shown = %+v; want nothing", in.shown)
	}
}

// TestOpen_Core: in a Herdr Core terminal the extension brings the
// terminal's reporter; in a multiplexer pane inside one, the pane's.
func TestOpen_Core(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no /dev/tty")
	}
	inHerdr(t, "t9")
	ext, err := open(context.Background(), extension.Env{})
	if _, ok := ext.Reporter.(*reporter); err != nil || !ok {
		t.Errorf("multiplexer inside Herdr Core: %+v, %v; want the pane's reporter", ext, err)
	}
	t.Setenv("HERDR_ENV", "")
	ext, err = open(context.Background(), extension.Env{})
	if r, ok := ext.Reporter.(*terminal); err != nil || !ok || r.path != tty || r.in != here {
		t.Errorf("in Herdr Core: %+v, %v; want the terminal's reporter", ext, err)
	}
}

// TestOpen_Nested: a nib started inside another one, as by its shell,
// leaves Herdr to that one.
func TestOpen_Nested(t *testing.T) {
	inHerdr(t, "t9")
	t.Setenv(ownerEnv, strconv.Itoa(os.Getppid()))
	if ext, err := open(context.Background(), extension.Env{}); err != nil || ext.Reporter != nil {
		t.Errorf("inside another nib: %+v, %v; want nothing", ext, err)
	}
}
