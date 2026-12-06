// Package permission decides whether a tool call may run.
package permission

import (
	"cmp"
	"context"
	"maps"
	"strings"
	"sync"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
)

// Mode is how much a session does without asking.
type Mode int

const (
	// Autonomous runs tool calls without asking.
	Autonomous Mode = iota
	// Approve asks the person before every non-exempt call.
	Approve
)

// Decision is the person's answer to a request.
type Decision int

const (
	// Deny refuses the call.
	Deny Decision = iota
	// Allow lets this one call run.
	Allow
	// AllowAlways lets it run and stops asking about similar calls.
	AllowAlways
)

// Check is what a policy says about one call.
type Check struct {
	// Skip lets the call run without asking.
	Skip bool
	// Detail is what the person is shown.
	Detail string
	// Reason says why the call is risky.
	Reason string
	// Scope names what [AllowAlways] covers.
	Scope string
	// Preview returns what the call would change.
	Preview func() string
}

// Policy inspects a call's raw JSON arguments.
type Policy func(args string) Check

// Unasked is the policy for a tool that only reads.
func Unasked(string) Check { return Check{Skip: true} }

// Asked is the policy that asks, showing the arguments.
func Asked(args string) Check { return Check{Detail: preview(args)} }

// Request is one call the person is asked about.
type Request struct {
	// Tool names the tool that wants to run.
	Tool string
	// CallID is the call's ID from its [event.AgentToolCall].
	CallID string
	// Args is the call's raw JSON arguments.
	Args string
	// Detail is what the call would do.
	Detail string
	// Reason says why the call is risky, when it is.
	Reason string
	// Preview is what the call would change.
	Preview string
}

// Asker gets the person's answer to a request.
type Asker func(ctx context.Context, r Request) (Decision, error)

// Watcher hears of each question put to the person.
type Watcher func(r Request) (answered func())

const (
	// rejected tells the model the person said no.
	rejected = "The person rejected this call. Try a different approach or move on."
	// nobody tells the model approve mode has no frontend.
	nobody = "This call needs the person's approval and this session has no way to ask. Do without it."
	// maxDetail bounds what is shown for a policy-less tool.
	maxDetail = 200
)

// Gate applies the mode to every tool call.
type Gate struct {
	s *session

	mu       sync.Mutex // guards policies
	policies map[string]Policy
}

// session is what the gates of one session share.
type session struct {
	mu       sync.Mutex
	mode     Mode
	asker    Asker
	watch    Watcher
	always   map[string]bool  // tool + "\x00" + scope
	approved map[string]grant // calls the person allowed, by ID, until they end
}

// New returns a Gate in the autonomous mode.
func New() *Gate {
	return &Gate{s: &session{always: map[string]bool{}, approved: map[string]grant{}}, policies: map[string]Policy{}}
}

// Overlay returns a gate with separate policies on g's session.
func (g *Gate) Overlay() *Gate {
	g.mu.Lock()
	defer g.mu.Unlock()
	return &Gate{s: g.s, policies: maps.Clone(g.policies)}
}

// SetAsker sets who is asked in the approve mode.
func (g *Gate) SetAsker(a Asker) {
	g.s.mu.Lock()
	g.s.asker = a
	g.s.mu.Unlock()
}

// OnAsk sets who is told while a question waits.
func (g *Gate) OnAsk(w Watcher) {
	g.s.mu.Lock()
	g.s.watch = w
	g.s.mu.Unlock()
}

// Register sets a tool's policy, replacing an earlier one.
func (g *Gate) Register(tool string, p Policy) {
	g.mu.Lock()
	g.policies[tool] = p
	g.mu.Unlock()
}

// SetMode switches the mode from the next tool call.
func (g *Gate) SetMode(m Mode) {
	g.s.mu.Lock()
	g.s.mode = m
	g.s.mu.Unlock()
}

// Mode returns the current mode.
func (g *Gate) Mode() Mode {
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	return g.s.mode
}

// Ask puts an outside question to the person.
func (g *Gate) Ask(ctx context.Context, r Request) (decision Decision, asked bool, err error) {
	asker := g.asker()
	if asker == nil {
		return Deny, false, nil
	}
	// The tool's policy fills in detail, reason and preview.
	g.mu.Lock()
	policy := g.policies[r.Tool]
	g.mu.Unlock()
	if policy != nil {
		check := policy(r.Args)
		r.Detail = cmp.Or(r.Detail, check.Detail)
		if check.Reason != "" {
			r.Reason = strings.TrimPrefix(r.Reason+"; "+check.Reason, "; ")
		}
		if check.Preview != nil && r.Preview == "" {
			r.Preview = check.Preview()
		}
	}
	if r.Detail == "" {
		r.Detail = preview(r.Args)
	}
	decision, err = asker(ctx, r)
	// A yes covers this call as asked about, for [Gate.Approved].
	if err == nil && decision != Deny && r.CallID != "" {
		g.allow(kit.BeforeToolCallInput{CallID: r.CallID, Name: r.Tool, Args: r.Args})
	}
	return decision, true, err
}

// grant is the tool and arguments one approval covers.
type grant struct {
	tool, args string
}

// Approved reports, once, whether the person allowed this very call.
func (g *Gate) Approved(c llm.ToolCall) bool {
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	allowed, ok := g.s.approved[c.ID]
	delete(g.s.approved, c.ID)
	return ok && allowed == grant{tool: c.Function.Name, args: c.Function.Arguments}
}

// Hooks returns the hooks that gate every call.
func (g *Gate) Hooks() kit.Hooks {
	return kit.Hooks{BeforeToolCall: g.before, AfterToolCall: g.after}
}

func (g *Gate) after(_ context.Context, c kit.AfterToolCallInput) (kit.AfterToolCallResult, error) {
	g.s.mu.Lock()
	delete(g.s.approved, c.CallID)
	g.s.mu.Unlock()
	return kit.AfterToolCallResult{}, nil
}

func (g *Gate) before(ctx context.Context, c kit.BeforeToolCallInput) (kit.BeforeToolCallResult, error) {
	if g.Mode() == Autonomous {
		return kit.BeforeToolCallResult{}, nil
	}
	g.mu.Lock()
	policy := g.policies[c.Name]
	g.mu.Unlock()
	// A tool without a policy is asked about.
	if policy == nil {
		policy = Asked
	}
	check := policy(c.Args)
	key := c.Name + "\x00" + check.Scope
	g.s.mu.Lock()
	known := g.s.always[key]
	g.s.mu.Unlock()
	switch {
	case check.Skip:
		return kit.BeforeToolCallResult{}, nil
	case known:
		return g.allow(c), nil
	}
	asker := g.asker()
	if asker == nil {
		return kit.BeforeToolCallResult{Block: true, Reason: nobody}, nil
	}
	req := Request{Tool: c.Name, CallID: c.CallID, Args: c.Args, Detail: check.Detail, Reason: check.Reason}
	if check.Preview != nil {
		req.Preview = check.Preview()
	}
	decision, err := asker(ctx, req)
	if err != nil {
		return kit.BeforeToolCallResult{}, err
	}
	switch decision {
	case AllowAlways:
		g.s.mu.Lock()
		g.s.always[key] = true
		g.s.mu.Unlock()
		return g.allow(c), nil
	case Allow:
		return g.allow(c), nil
	}
	return kit.BeforeToolCallResult{Block: true, Reason: rejected}, nil
}

// asker returns the current asker, wrapped with the watcher.
func (g *Gate) asker() Asker {
	g.s.mu.Lock()
	ask, watch := g.s.asker, g.s.watch
	g.s.mu.Unlock()
	if ask == nil || watch == nil {
		return ask
	}
	return func(ctx context.Context, r Request) (Decision, error) {
		defer watch(r)()
		return ask(ctx, r)
	}
}

// allow lets the call run, recording approval for [Gate.Approved].
func (g *Gate) allow(c kit.BeforeToolCallInput) kit.BeforeToolCallResult {
	g.s.mu.Lock()
	g.s.approved[c.CallID] = grant{tool: c.Name, args: c.Args}
	g.s.mu.Unlock()
	return kit.BeforeToolCallResult{}
}

// preview shortens raw arguments to something a person can read.
func preview(args string) string {
	if len(args) <= maxDetail {
		return args
	}
	return strings.ToValidUTF8(args[:maxDetail], "") + "…"
}
