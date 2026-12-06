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

// recorder records what it is told; hold blocks Report.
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

// started returns a started tracker and its event feed.
func started() (*Tracker, func(event.Event)) {
	tr := New()
	tr.Start()
	return tr, tr.Follow()
}

// TestTracker_Status checks statuses from turns, questions and replies.
func TestTracker_Status(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr, observe := started()
		defer tr.Close()
		r := &recorder{}
		tr.Add(r)
		check(t, r, "idle")

		observe(event.AgentTurnStart{})
		synctest.Wait()
		observe(event.AgentTurnStart{})
		observe(event.AgentToken{Text: "hi"})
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
		observe(event.AgentWaiting{})
		synctest.Wait()
		observe(event.AgentDone{})
		check(t, r, "idle", "working", "blocked approve bash", "blocked a form", "blocked approve bash", "working", "done")
	})
}

// TestTracker_Asked checks each question keeps its own number.
func TestTracker_Asked(t *testing.T) {
	tr, _ := started()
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

// asks is a recorder told each question; wait blocks Asked.
type asks struct {
	recorder
	wait      chan struct{}
	questions []string
}

func (a *asks) Asked(_ context.Context, s Status) error {
	if a.wait != nil {
		<-a.wait
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.questions = append(a.questions, s.Message)
	return nil
}

// TestTracker_Questions checks questions are told once, in order.
func TestTracker_Questions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr, _ := started()
		defer tr.Close()
		a := &asks{recorder: recorder{hold: make(chan struct{})}}
		tr.Add(a)
		synctest.Wait() // its first report waits on hold
		first := tr.Ask(Permission, "approve bash")
		second := tr.Ask(Input, "a form")
		second()
		close(a.hold)
		check(t, &a.recorder, "idle", "blocked approve bash")
		first()
		synctest.Wait()
		a.mu.Lock()
		defer a.mu.Unlock()
		if want := []string{"approve bash", "a form"}; !slices.Equal(a.questions, want) {
			t.Errorf("questions told %q; want %q", a.questions, want)
		}
	})
}

// TestTracker_AnsweredWhileTold checks a question answered meanwhile stays unreported.
func TestTracker_AnsweredWhileTold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr, _ := started()
		defer tr.Close()
		a := &asks{wait: make(chan struct{})}
		tr.Add(a)
		synctest.Wait()
		answered := tr.Ask(Permission, "approve bash")
		synctest.Wait() // Asked waits on wait
		answered()
		close(a.wait)
		check(t, &a.recorder, "idle")
	})
}

// TestTracker_Latest checks a slow reporter gets the latest status.
func TestTracker_Latest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr, observe := started()
		defer tr.Close()
		slow, fast := &recorder{hold: make(chan struct{})}, &recorder{}
		tr.Add(slow)
		tr.Add(fast)
		synctest.Wait() // the slow one's first report waits on hold
		observe(event.AgentTurnStart{})
		synctest.Wait()
		done := tr.Ask(Permission, "approve edit")
		synctest.Wait()
		done()
		check(t, fast, "idle", "working", "blocked approve edit", "working")
		close(slow.hold)
		check(t, slow, "idle", "working")
	})
}

// TestTracker_Follow checks a followed agent replaces the previous one.
func TestTracker_Follow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr, old := started()
		defer tr.Close()
		r := &recorder{}
		tr.Add(r)
		synctest.Wait()
		old(event.AgentTurnStart{})
		synctest.Wait()
		observe := tr.Follow()
		synctest.Wait()
		observe(event.AgentTurnStart{})
		synctest.Wait()
		old(event.AgentDone{})
		check(t, r, "idle", "working", "idle", "working")
	})
}

// TestTracker_Unstarted checks a reporter is told nothing before Start.
func TestTracker_Unstarted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := New()
		r := &recorder{}
		tr.Add(r)
		tr.Follow()(event.AgentTurnStart{})
		tr.Ask(Permission, "approve bash")
		tr.Close()
		check(t, r)
	})
}

// TestTracker_AskedBeforeStart checks early questions are told at Start.
func TestTracker_AskedBeforeStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := New()
		defer tr.Close()
		a := &asks{}
		tr.Add(a)
		tr.Ask(Permission, "approve bash")
		synctest.Wait()
		a.mu.Lock()
		early := slices.Clone(a.questions)
		a.mu.Unlock()
		if len(early) > 0 {
			t.Errorf("before Start, told %q; want nothing", early)
		}
		tr.Start()
		check(t, &a.recorder, "blocked approve bash")
		a.mu.Lock()
		defer a.mu.Unlock()
		if want := []string{"approve bash"}; !slices.Equal(a.questions, want) {
			t.Errorf("questions told %q; want %q", a.questions, want)
		}
	})
}

// TestTracker_Release checks removed and closed reporters are released.
func TestTracker_Release(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr, observe := started()
		gone, kept := &recorder{}, &recorder{fail: errors.New("no herdr")}
		remove := tr.Add(gone)
		tr.Add(kept)
		synctest.Wait()
		remove()
		remove()
		observe(event.AgentTurnStart{})
		check(t, gone, "idle", "released")
		tr.Close()
		tr.Close()
		check(t, kept, "idle", "working", "released")

		late := &recorder{}
		tr.Add(late)()
		observe(event.AgentDone{})
		check(t, late)
	})
}

// TestTracker_Nil checks a nil Tracker takes every call.
func TestTracker_Nil(t *testing.T) {
	var tr *Tracker
	tr.Add(&recorder{})()
	tr.Start()
	tr.Follow()(event.AgentTurnStart{})
	tr.Ask(Permission, "x")()
	tr.Close()
}

// TestState_String checks the names a log shows.
func TestState_String(t *testing.T) {
	for s, want := range map[State]string{0: "unknown", Idle: "idle", Done: "done", Working: "working", Blocked: "blocked"} {
		if got := s.String(); got != want {
			t.Errorf("%d.String() = %q; want %q", s, got, want)
		}
	}
}
