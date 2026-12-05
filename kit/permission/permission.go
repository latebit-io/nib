// Package permission decides whether a tool call may run: unasked in
// the autonomous mode, and by asking the person in the approve mode.
// The decision is deterministic: no model takes part in it.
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
	// Autonomous runs tool calls without asking. It is the default.
	// Tools keep whatever refusals of their own they have.
	Autonomous Mode = iota
	// Approve asks the person before every call that is not exempt.
	Approve
)

// Decision is the person's answer to a request.
type Decision int

const (
	// Deny refuses the call. The model is told and can try something else.
	Deny Decision = iota
	// Allow lets this one call run.
	Allow
	// AllowAlways lets it run and stops asking about calls like it for
	// the rest of the session.
	AllowAlways
)

// Check is what a policy says about one call.
type Check struct {
	// Skip lets the call run without asking: it changes nothing.
	Skip bool
	// Detail is what the person is shown: the command, the path.
	Detail string
	// Reason says why the call is risky. Empty for an ordinary call.
	Reason string
	// Scope names what [AllowAlways] covers. Calls with the same tool
	// and scope are not asked about again. Empty means this tool, always.
	Scope string
	// Preview returns what the call would change, such as a diff, shown
	// in lines under the question. Called only when the person is asked.
	// Optional.
	Preview func() string
}

// Policy inspects a call's raw JSON arguments.
type Policy func(args string) Check

// Unasked is the policy for a tool that only reads.
func Unasked(string) Check { return Check{Skip: true} }

// Asked is the policy for a tool nothing is known about: the person is
// shown its arguments. A tool with no policy gets it.
func Asked(args string) Check { return Check{Detail: preview(args)} }

// Request is one call the person is asked about.
type Request struct {
	// Tool is the name of the tool that wants to run.
	Tool string
	// CallID is the call's ID, as its [event.AgentToolCall] carries it:
	// a frontend that shows calls puts the question with the right one.
	CallID string
	// Args is the call's raw JSON arguments.
	Args string
	// Detail is what the call would do.
	Detail string
	// Reason says why the call is risky, when it is.
	Reason string
	// Preview is what the call would change, when its policy shows it.
	Preview string
}

// Asker puts a request to the person and returns the answer. It is a
// callback, not an event: the run waits on it, and a frontend that does
// not provide one cannot leave the run hanging.
type Asker func(ctx context.Context, r Request) (Decision, error)

// Watcher is told of each question as it goes to the person, and calls
// the func it returns once the question is answered or given up.
type Watcher func(r Request) (answered func())

const (
	// rejected is what the model reads when the person says no.
	rejected = "The person rejected this call. Try a different approach or move on."
	// nobody is what it reads when the approve mode has no frontend.
	nobody = "This call needs the person's approval and this session has no way to ask. Do without it."
	// maxDetail bounds what is shown for a tool that has no policy.
	maxDetail = 200
)

// Gate applies the mode to every tool call. A session's gates share the
// mode, who is asked and what was allowed (kept for the session only: a
// list in the project could be planted by it); each has its own policies.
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

// New returns a Gate in the autonomous mode, with nobody to ask yet.
func New() *Gate {
	return &Gate{s: &session{always: map[string]bool{}, approved: map[string]grant{}}, policies: map[string]Policy{}}
}

// Overlay returns a gate for tools of their own, such as a subagent's in
// a worktree: its policies start as a copy of g's and stay apart; mode,
// asker and "always" answers are g's session's, for both alike.
func (g *Gate) Overlay() *Gate {
	g.mu.Lock()
	defer g.mu.Unlock()
	return &Gate{s: g.s, policies: maps.Clone(g.policies)}
}

// SetAsker sets who is asked in the approve mode. Without one, every
// call that would be asked about is refused.
func (g *Gate) SetAsker(a Asker) {
	g.s.mu.Lock()
	g.s.asker = a
	g.s.mu.Unlock()
}

// OnAsk sets who is told while a question waits on the person, such as
// a status shown outside the session. Nil tells nobody.
func (g *Gate) OnAsk(w Watcher) {
	g.s.mu.Lock()
	g.s.watch = w
	g.s.mu.Unlock()
}

// Register sets the policy for a tool, replacing an earlier one. A
// tool with no policy is asked about, showing its arguments.
func (g *Gate) Register(tool string, p Policy) {
	g.mu.Lock()
	g.policies[tool] = p
	g.mu.Unlock()
}

// SetMode switches the mode. It applies from the next tool call.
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

// Ask puts a question that is not the gate's own, such as a plugin
// hook's, to the person in either mode. asked is false when the session
// has nobody to ask.
func (g *Gate) Ask(ctx context.Context, r Request) (decision Decision, asked bool, err error) {
	asker := g.asker()
	if asker == nil {
		return Deny, false, nil
	}
	// Shown as the gate's own question would be: the tool's reading of the
	// arguments, its warning and what the call would change.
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

// grant is what one approval covers: the tool and its exact arguments.
type grant struct {
	tool, args string
}

// Approved reports, once, whether the person allowed this very call:
// same ID, same tool, same arguments, while it runs. A tool with a
// refusal of its own lifts it for such a call and no other.
func (g *Gate) Approved(c llm.ToolCall) bool {
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	allowed, ok := g.s.approved[c.ID]
	delete(g.s.approved, c.ID)
	return ok && allowed == grant{tool: c.Function.Name, args: c.Function.Arguments}
}

// Hooks returns the hooks that put the gate in front of every call and
// end each approval with its call, whether the tool used it or not.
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
	// A tool nobody described may do anything, so it is asked about.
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

// asker returns who is asked now, with the watcher told while it waits.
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

// allow lets the call run and records the approval for [Gate.Approved].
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
