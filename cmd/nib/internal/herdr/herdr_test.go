package herdr

import (
	"context"
	"testing"

	"github.com/latebit-io/nib/kit/extension"
)

// TestOpen: in a Herdr pane it can name, the extension brings the pane's
// reporter; without any one of Herdr's variables, nothing.
func TestOpen(t *testing.T) {
	full := map[string]string{"HERDR_ENV": "1", "HERDR_BIN_PATH": "/bin/herdr", "HERDR_PANE_ID": "p7"}
	for k, v := range full {
		t.Setenv(k, v)
	}
	ext, err := open(context.Background(), extension.Env{})
	if r, ok := ext.Reporter.(*reporter); err != nil || !ok || r.bin != "/bin/herdr" || r.pane != "p7" {
		t.Errorf("in Herdr: %+v, %v; want the pane's reporter", ext, err)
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
