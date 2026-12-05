// Package presence tells the tools around a session, such as a terminal
// multiplexer, whether its agent is working, blocked on the person or
// idle: they implement [Reporter], and a [Tracker] reports to them.
package presence

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"github.com/latebit-io/nib/kit/event"
)

// State is what the agent is doing. The zero value is no state yet; a
// higher one needs the person sooner.
type State int

const (
	// Idle is an agent that has not yet run, waiting for a first message.
	Idle State = iota + 1
	// Done is an agent whose run has ended, waiting for the next message.
	Done
	// Working is an agent at work on a run.
	Working
	// Blocked is a run waiting on the person to answer a question.
	Blocked
)

// String returns the state's name for a log.
func (s State) String() string {
	switch s {
	case Idle:
		return "idle"
	case Done:
		return "done"
	case Working:
		return "working"
	case Blocked:
		return "blocked"
	}
	return "unknown"
}

// Question is what a blocked agent waits on.
type Question int

const (
	// Permission is a tool call waiting for the person's approval.
	Permission Question = iota + 1
	// Input is a question from a server, such as a form to fill.
	Input
)

// Status is what a [Reporter] is told.
type Status struct {
	State State
	// Question is what a Blocked agent waits on; zero otherwise.
	Question Question
	// Asked numbers a Blocked agent's question, a newer one higher: the
	// same question told again keeps its number.
	Asked uint64
	// Message says what a Blocked agent waits on: one line, safe to show.
	Message string
}

// Reporter passes the status on. Its calls come one at a time, Report
// with the latest status only: a slow one delays only itself.
type Reporter interface {
	// Report says the agent's status is now s. ctx ends when the reporter
	// is removed, and the call with it.
	Report(ctx context.Context, s Status) error
	// Release says the session is over: the agent is no longer there. The
	// session waits for it, so it hands off what may hang, never waits on it.
	Release() error
}

// AskReporter is a [Reporter] also told of each question put to the
// person, once and in order, where Report keeps to the latest status.
// One still untold when the reporter is removed is not: its session ends.
type AskReporter interface {
	Reporter
	// Asked says the agent is blocked on s's question.
	Asked(ctx context.Context, s Status) error
}

// Tracker works out the status and reports it to each reporter from a
// goroutine of the reporter's own, once started. A nil Tracker tracks
// nothing. Close it when the session ends.
type Tracker struct {
	ctx    context.Context // ends at Close
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu        sync.Mutex
	started   bool
	following uint64   // the agent whose events count, numbered by Follow
	state     State    // the followed agent's
	asks      []Status // the questions waiting, oldest first
	asked     uint64   // the last question's number
	entries   []*entry
}

// entry is one reporter and its goroutine's signals.
type entry struct {
	r    Reporter
	wake chan struct{} // a status to read; one pending covers more
	asks []Status      // questions to tell an AskReporter, guarded by mu
	gone chan struct{} // closed once released
}

// New returns a Tracker with no reporters, the agent idle.
func New() *Tracker {
	ctx, cancel := context.WithCancel(context.Background())
	return &Tracker{ctx: ctx, cancel: cancel, state: Idle}
}

// Add reports to r from now on, starting with the status as it is. The
// func returned releases r and waits for that.
func (t *Tracker) Add(r Reporter) (remove func()) {
	if t == nil {
		return func() {}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ctx.Err() != nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(t.ctx)
	e := &entry{r: r, wake: make(chan struct{}, 1), gone: make(chan struct{})}
	e.wake <- struct{}{} // the first status goes out at once
	t.entries = append(t.entries, e)
	t.wg.Add(1)
	go t.serve(ctx, e)
	return func() {
		t.mu.Lock()
		t.entries = slices.DeleteFunc(t.entries, func(x *entry) bool { return x == e })
		t.mu.Unlock()
		cancel()
		<-e.gone
	}
}

// Start begins reporting: until then reporters are told nothing, and one
// told nothing is not released. A session starts it once it has an agent.
func (t *Tracker) Start() { t.update(func() { t.started = true }) }

// Follow returns what feeds the tracker an agent's events, in place of
// the agent followed before: that one's late events change nothing. The
// agent starts idle; a turn starting means working, a wait for a reply or
// the run's end done.
func (t *Tracker) Follow() (observe func(event.Event)) {
	var mine uint64
	t.update(func() {
		t.following++
		mine, t.state = t.following, Idle
	})
	set := func(s State) {
		t.update(func() {
			if t.following == mine {
				t.state = s
			}
		})
	}
	return func(ev event.Event) {
		switch ev.(type) {
		case event.AgentTurnStart:
			set(Working)
		case event.AgentWaiting, event.AgentDone:
			set(Done)
		}
	}
}

// Ask marks the agent blocked on q until the func returned is called.
// With several questions waiting, the newest is reported.
func (t *Tracker) Ask(q Question, message string) (answered func()) {
	var n uint64
	t.update(func() {
		t.asked++
		n = t.asked
		s := Status{State: Blocked, Question: q, Asked: n, Message: message}
		t.asks = append(t.asks, s)
		for _, e := range t.entries {
			if _, ok := e.r.(AskReporter); ok {
				e.asks = append(e.asks, s)
			}
		}
	})
	return func() {
		t.update(func() { t.asks = slices.DeleteFunc(t.asks, func(s Status) bool { return s.Asked == n }) })
	}
}

// Close releases every reporter and waits for that. A second call does
// nothing more.
func (t *Tracker) Close() {
	if t == nil {
		return
	}
	// Under the lock: an Add either finds the tracker closed or is waited for.
	t.mu.Lock()
	t.cancel()
	t.mu.Unlock()
	t.wg.Wait()
}

// update changes what the status is made of and wakes every reporter.
func (t *Tracker) update(change func()) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	change()
	for _, e := range t.entries {
		select {
		case e.wake <- struct{}{}:
		default:
		}
	}
}

// questions takes the questions waiting to be told to e; before Start,
// none, and they keep waiting.
func (t *Tracker) questions(e *entry) []Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.started {
		return nil
	}
	asks := e.asks
	e.asks = nil
	return asks
}

// status returns the status now, zero before Start.
func (t *Tracker) status() Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch n := len(t.asks); {
	case !t.started:
		return Status{}
	case n > 0:
		return t.asks[n-1]
	}
	return Status{State: t.state}
}

// serve tells e's reporter each question, then each status that differs
// from the last it was told, until ctx ends, then releases it.
func (t *Tracker) serve(ctx context.Context, e *entry) {
	defer t.wg.Done()
	defer close(e.gone)
	asker, _ := e.r.(AskReporter)
	var sent Status
	for {
		select {
		case <-ctx.Done():
			if sent.State == 0 {
				return
			}
			if err := e.r.Release(); err != nil {
				slog.Debug("presence: release", "err", err)
			}
			return
		case <-e.wake:
		}
		for _, s := range t.questions(e) {
			if err := asker.Asked(ctx, s); err != nil {
				slog.Debug("presence: question", "err", err)
			}
		}
		// After the questions: one may have been answered while told.
		now := t.status()
		if now == sent {
			continue
		}
		// Recorded either way: a failed status is not sent again, as the
		// next change may already have made it stale.
		if err := e.r.Report(ctx, now); err != nil {
			slog.Debug("presence: report", "state", now.State, "err", err)
		}
		sent = now
	}
}
