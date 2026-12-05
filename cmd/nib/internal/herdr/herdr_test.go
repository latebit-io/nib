package herdr

import (
	"context"
	"os"
	"strconv"
	"testing"

	"github.com/latebit-io/nib/kit/extension"
)

// TestOpen: in a Herdr pane it can name, the extension brings the pane's
// reporter and marks this process as the one reporting; without any one
// of Herdr's variables, nothing.
func TestOpen(t *testing.T) {
	full := map[string]string{"HERDR_ENV": "1", "HERDR_BIN_PATH": "/bin/herdr", "HERDR_PANE_ID": "p7"}
	for k, v := range full {
		t.Setenv(k, v)
	}
	t.Setenv(ownerEnv, "")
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
	for drop := range full {
		t.Run("without "+drop, func(t *testing.T) {
			t.Setenv(drop, "")
			if ext, err := open(context.Background(), extension.Env{}); err != nil || ext.Reporter != nil {
				t.Errorf("%+v, %v; want nothing", ext, err)
			}
		})
	}
}

// TestOpen_Nested: a nib started inside another one, as by its shell,
// leaves the pane to that one.
func TestOpen_Nested(t *testing.T) {
	t.Setenv("HERDR_ENV", "1")
	t.Setenv("HERDR_BIN_PATH", "/bin/herdr")
	t.Setenv("HERDR_PANE_ID", "p7")
	t.Setenv(ownerEnv, strconv.Itoa(os.Getppid()))
	if ext, err := open(context.Background(), extension.Env{}); err != nil || ext.Reporter != nil {
		t.Errorf("inside another nib: %+v, %v; want nothing", ext, err)
	}
}
