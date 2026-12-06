// Package presence reports an agent's state to surrounding tools.
package presence

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"github.com/latebit-io/nib/kit/event"
)

// State is what the agent is doing.
type State int

const (
	// Idle is an agent waiting for its first message.
	Idle State = iota + 1
	// Done is an agent waiting after its run ended.
	Done
	// Working is an agent at work on a run.
	Working
	// Blocked is a run waiting for the person's answer.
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
	// Input is a server's question, such as a form.
	Input
)

// Status is what a [Reporter] is told.
type Status struct {
	State State
	// Question is what a Blocked agent waits on; zero otherwise.
	Question Question
	// Asked numbers a Blocked agent's question; newer is higher.
	Asked uint64
	// Message says what a Blocked agent waits on.
	Message string
}

// Reporter receives the agent's status.
type Reporter interface {
	// Report says the agent's status is now s.
	Report(ctx context.Context, s Status) error
	// Release says the session is over.
	Release() error
}

// AskReporter is a [Reporter] also told of each question.
type AskReporter interface {
	Reporter
	// Asked says the agent is blocked on s's question.
	Asked(ctx context.Context, s Status) error
}

// Tracker works out the status and tells each reporter.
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

// Add reports to r from now, current status first.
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

// Start begins reporting to reporters.
func (t *Tracker) Start() { t.update(func() { t.started = true }) }

// Follow returns what feeds the tracker an agent's events.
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

// Ask marks the agent blocked on q until answered.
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

// Close releases every reporter and waits.
func (t *Tracker) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.cancel()
	t.mu.Unlock()
	t.wg.Wait()
}

// update applies change and wakes every reporter.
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

// questions takes e's untold questions; none before Start.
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

// serve reports to e until ctx ends, then releases.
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
		// The status is read after the questions are told.
		now := t.status()
		if now == sent {
			continue
		}
		// A failed status is not sent again.
		if err := e.r.Report(ctx, now); err != nil {
			slog.Debug("presence: report", "state", now.State, "err", err)
		}
		sent = now
	}
}
