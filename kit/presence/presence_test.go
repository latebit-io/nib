package presence

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/latebit-io/nib/kit/event"
)

// recorder keeps what it was told; hold, when set, keeps Report waiting.
type recorder struct {
	mu   sync.Mutex
	log  []string
	hold chan struct{}
	fail error
}

func (r *recorder) Report(_ context.Context, s Status) error {
	if r.hold != nil {
		<-r.hold
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	line := s.State.String()
	if s.Message != "" {
		line += " " + s.Message
	}
	r.log = append(r.log, line)
	return r.fail
}

func (r *recorder) Release() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log = append(r.log, "released")
	return r.fail
}

func check(t *testing.T, r *recorder, want ...string) {
	t.Helper()
	synctest.Wait()
	r.mu.Lock()
	got := slices.Clone(r.log)
	r.mu.Unlock()
	if !slices.Equal(got, want) {
		t.Errorf("told %q; want %q", got, want)
	}
}

// TestTracker_Status: turns mean working, a question blocked (the newest
// one while several wait), a reply or the end idle; nothing is said twice.
func TestTracker_Status(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := New()
		defer tr.Close()
		r := &recorder{}
		tr.Add(r)
		check(t, r, "idle")

		tr.Observe(event.AgentTurnStart{})
		synctest.Wait()
		tr.Observe(event.AgentTurnStart{})
		tr.Observe(event.AgentToken{Text: "hi"})
		check(t, r, "idle", "working")

		first := tr.Ask(Permission, "approve bash")
		synctest.Wait()
		second := tr.Ask(Input, "a form")
		synctest.Wait()
		second()
		synctest.Wait()
		first()
		first()
		synctest.Wait()
		tr.Observe(event.AgentWaiting{})
		synctest.Wait()
		tr.Observe(event.AgentDone{})
		check(t, r, "idle", "working", "blocked approve bash", "blocked a form", "blocked approve bash", "working", "idle")
	})
}

// TestTracker_Asked: each question has a number of its own, kept when
// it is reported again.
func TestTracker_Asked(t *testing.T) {
	tr := New()
	defer tr.Close()
	first := tr.Ask(Permission, "x")
	second := tr.Ask(Permission, "x")
	newer := tr.status()
	second()
	if older := tr.status(); older.Asked >= newer.Asked || older.Message != newer.Message {
		t.Errorf("questions numbered %d then %d; want the older one lower", older.Asked, newer.Asked)
	}
	first()
}

// TestTracker_Latest: a slow reporter holds up no other, and is told the
// latest status once it is free, not each one it missed.
func TestTracker_Latest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := New()
		defer tr.Close()
		slow, fast := &recorder{hold: make(chan struct{})}, &recorder{}
		tr.Add(slow)
		tr.Add(fast)
		synctest.Wait() // the slow one's first report waits on hold
		tr.Observe(event.AgentTurnStart{})
		synctest.Wait()
		done := tr.Ask(Permission, "approve edit")
		synctest.Wait()
		done()
		check(t, fast, "idle", "working", "blocked approve edit", "working")
		close(slow.hold)
		check(t, slow, "idle", "working")
	})
}

// TestTracker_Release: a removed reporter is released and told nothing
// more; Close releases the rest; a failure is not retried.
func TestTracker_Release(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := New()
		gone, kept := &recorder{}, &recorder{fail: errors.New("no herdr")}
		remove := tr.Add(gone)
		tr.Add(kept)
		synctest.Wait()
		remove()
		remove()
		tr.Observe(event.AgentTurnStart{})
		check(t, gone, "idle", "released")
		tr.Close()
		tr.Close()
		check(t, kept, "idle", "working", "released")

		late := &recorder{}
		tr.Add(late)()
		tr.Observe(event.AgentDone{})
		check(t, late)
	})
}

// TestTracker_Nil: a nil Tracker takes every call and tracks nothing.
func TestTracker_Nil(t *testing.T) {
	var tr *Tracker
	tr.Add(&recorder{})()
	tr.Observe(event.AgentTurnStart{})
	tr.Ask(Permission, "x")()
	tr.Close()
}

// TestState_String: the names a log shows.
func TestState_String(t *testing.T) {
	for s, want := range map[State]string{0: "unknown", Idle: "idle", Working: "working", Blocked: "blocked"} {
		if got := s.String(); got != want {
			t.Errorf("%d.String() = %q; want %q", s, got, want)
		}
	}
}
