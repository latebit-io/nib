package herdr

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/latebit-io/nib/kit/presence"
)

// fakeTTY is a file standing in for the terminal.
func fakeTTY(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tty")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// records returns the OSC 7501 records written to path, in order.
func records(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rest := string(data); rest != ""; {
		seq, after, ok := strings.Cut(rest, "\a")
		fields, found := strings.CutPrefix(seq, "\x1b]7501;")
		if !ok || !found {
			t.Fatalf("not OSC 7501 records: %q", data)
		}
		out, rest = append(out, fields), after
	}
	return out
}

// b64 is s as a record carries it.
func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// TestTerminal: each change is one record naming nib; a block says what
// kind and why, its message in base64; the last session leaving clears
// the terminal.
func TestTerminal(t *testing.T) {
	path := fakeTTY(t)
	r := &terminal{path: path, in: newSessions()}
	ctx := context.Background()
	for _, s := range []presence.Status{
		{State: presence.Idle},
		{State: presence.Working},
		{State: presence.Working},
		{State: presence.Blocked, Question: presence.Permission, Message: "nib needs your permission to use bash"},
		{State: presence.Blocked, Question: presence.Input, Message: "nib needs your input for docs"},
		{State: presence.Done},
	} {
		if err := r.Report(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Release(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"state=idle:app=nib",
		"state=working:app=nib",
		"state=blocked:app=nib:kind=permission:msg=" + b64("nib needs your permission to use bash"),
		"state=blocked:app=nib:kind=question:msg=" + b64("nib needs your input for docs"),
		"state=done:app=nib",
		"state=clear",
	}
	if got := records(t, path); !slices.Equal(got, want) {
		t.Errorf("records %q; want %q", got, want)
	}
	if r.Report(ctx, presence.Status{}) == nil {
		t.Error("a status with no state was written; want it refused")
	}
}

// TestTerminal_Sessions: sessions of one process share the terminal,
// which shows the one needing the person soonest; a failed write is
// written again by the next report.
func TestTerminal_Sessions(t *testing.T) {
	path := fakeTTY(t)
	in := newSessions()
	a, b := &terminal{path: filepath.Join(t.TempDir(), "gone", "tty"), in: in}, &terminal{path: path, in: in}
	ctx := context.Background()
	if a.Report(ctx, presence.Status{State: presence.Working}) == nil {
		t.Fatal("unwritable terminal: no error")
	}
	for _, s := range []presence.Status{
		{State: presence.Working}, // a's failed write, written now
		{State: presence.Idle},    // a still works
		{State: presence.Blocked, Message: "approve bash"},
	} {
		if err := b.Report(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	a.path = path
	if err := b.Release(); err != nil {
		t.Fatal(err)
	}
	if err := a.Release(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"state=working:app=nib",
		"state=blocked:app=nib:msg=" + b64("approve bash"),
		"state=working:app=nib",
		"state=clear",
	}
	if got := records(t, path); !slices.Equal(got, want) {
		t.Errorf("records %q; want %q", got, want)
	}
}
