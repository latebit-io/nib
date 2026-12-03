// Package conversation carries one conversation across an agent's runs:
// what a frontend that talks to a person turn by turn needs under it.
// A run ends, or is stopped, and the next message goes on from there.
package conversation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/event"
)

// eventBuffer is the subscription inbox. Tokens arrive in bursts while
// the frontend is busy showing them.
const eventBuffer = 256

// MaxStopContinuations bounds how often a frontend's stop hook may send
// the agent back to work before the person speaks again.
const MaxStopContinuations = 3

// Phase is where the conversation is.
type Phase int

const (
	// Idle: no run; the next message starts one.
	Idle Phase = iota
	// Running: the agent is working.
	Running
	// Waiting: the run is parked until the person replies.
	Waiting
)

// Conversation is one agent and what was said so far. It is not safe
// for concurrent use: one goroutine drives it, reading [Conversation.Events]
// and handing each to [Conversation.Observe].
type Conversation struct {
	agent   *kit.Agent
	system  string // the agent's system prompt, resent with each run
	sub     *kit.Subscription
	history []llm.Message // the conversation so far, without the system message
	phase   Phase
	// continued counts the messages a stop hook sent since the person spoke.
	continued int
}

// New returns a conversation with agent, subscribed to its events.
// system is the agent's system prompt: a new run needs it again.
func New(agent *kit.Agent, system string) (*Conversation, error) {
	c := &Conversation{system: system}
	if err := c.attach(agent); err != nil {
		return nil, err
	}
	return c, nil
}

// attach subscribes to agent and makes it the conversation's agent.
func (c *Conversation) attach(agent *kit.Agent) error {
	// A frontend that falls behind holds the agent up: a dropped token
	// would be a hole in the answer the person reads.
	sub, err := agent.Subscribe(kit.SubscribeOptions{BufferSize: eventBuffer, OnStreamingFull: kit.Block})
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	c.agent, c.sub = agent, sub
	return nil
}

// Events delivers the agent's events. Read it again after a Swap.
func (c *Conversation) Events() <-chan event.Event { return c.sub.Events() }

// Phase returns where the conversation is.
func (c *Conversation) Phase() Phase { return c.phase }

// Agent returns the agent the conversation is with now.
func (c *Conversation) Agent() *kit.Agent { return c.agent }

// Send gives text to the agent as the person's message, with any images
// they attached: a new run when none is active, a reply to a parked one.
// During a run, use Reply.
func (c *Conversation) Send(ctx context.Context, text string, images ...llm.Image) error {
	if c.phase == Idle {
		return c.start(ctx, text, images)
	}
	if !c.Reply(ctx, text, images...) {
		return errors.New("the agent did not take the reply")
	}
	return nil
}

// Reply offers text, with any images, to a run that is parked or working,
// and reports whether the agent took it: a full queue or a run just ended
// does not.
func (c *Conversation) Reply(ctx context.Context, text string, images ...llm.Image) bool {
	if !c.agent.ReplyMessage(ctx, llm.Message{Content: text, Images: images}) {
		return false
	}
	c.phase = Running
	return true
}

// start begins a run with the conversation so far, text and images. A new
// run starts with no transcript, so the earlier exchange is sent again.
func (c *Conversation) start(ctx context.Context, text string, images []llm.Image) error {
	msgs := make([]llm.Message, 0, len(c.history)+2)
	if c.system != "" {
		msgs = append(msgs, llm.Message{Role: "system", Content: c.system})
	}
	msgs = append(msgs, c.history...)
	msgs = append(msgs, llm.Message{Role: "user", Content: text, Images: images})
	if err := c.agent.PromptWithMessages(ctx, msgs); err != nil {
		return err
	}
	c.phase = Running
	return nil
}

// Observe follows the run through one of its events: a parked run
// waits, and a finished one leaves its transcript for the next message.
// The frontend hands it every event before acting on it.
func (c *Conversation) Observe(ev event.Event) {
	switch done := ev.(type) {
	case event.AgentWaiting:
		c.phase = Waiting
	case event.AgentDone:
		c.ended(done)
	}
}

// CatchUp follows the events nobody has read, for a frontend that reads
// only while it has a turn: a parked run can end in between.
func (c *Conversation) CatchUp() {
	for {
		select {
		case ev := <-c.sub.Events():
			c.Observe(ev)
		default:
			return
		}
	}
}

// PersonSpoke starts the count of stop-hook messages again.
func (c *Conversation) PersonSpoke() { c.continued = 0 }

// Continue asks stop, once the agent has finished answering with
// answer, whether to send it back to work, and sends what it returns.
// sent is that message, or empty: nothing to send, or the cap was reached.
func (c *Conversation) Continue(ctx context.Context, stop func(ctx context.Context, answer string, active bool) string, answer string) (sent string, err error) {
	if stop == nil || c.phase == Running || c.continued >= MaxStopContinuations {
		return "", nil
	}
	next := stop(ctx, answer, c.continued > 0)
	if next == "" {
		return "", nil
	}
	c.continued++
	return next, c.Send(ctx, next)
}

// ContinueNote tells the person a hook sent the agent back to work.
func ContinueNote(sent string) string {
	return "(a hook asks the agent to go on: " + strings.Join(strings.Fields(sent), " ") + ")"
}

// ended records the end of a run. A request the provider refused as it
// was, in a run that added images, has its images taken out: a model
// that cannot take them would refuse every later turn.
func (c *Conversation) ended(done event.AgentDone) {
	before := len(c.history)
	c.finish()
	added := c.history[min(before, len(c.history)):]
	if refusedRequest(done) && slices.ContainsFunc(added, func(m llm.Message) bool { return len(m.Images) > 0 }) {
		c.dropImages()
	}
}

// refusals are how a provider says the request itself was wrong: the
// HTTP status, as some relays stream it, or the error's type.
var refusals = []string{"400", "413", "invalid_request_error", "request_too_large"}

// refusedRequest reports whether a run ended on a provider refusing the
// request as it was. A rate limit, a lost connection or a quota is not.
func refusedRequest(done event.AgentDone) bool {
	if done.Reason != event.EndError {
		return false
	}
	if status, ok := errors.AsType[*llm.StatusError](done.Err); ok {
		return slices.Contains(refusals, strconv.Itoa(status.StatusCode))
	}
	stream, ok := errors.AsType[*llm.StreamError](done.Err)
	return ok && slices.Contains(refusals, stream.Code)
}

// dropImages takes the images out of the transcript, saying where they were.
func (c *Conversation) dropImages() {
	for i := range c.history {
		if n := len(c.history[i].Images); n > 0 {
			c.history[i].Images = nil
			c.history[i].Content = strings.TrimSpace(c.history[i].Content + fmt.Sprintf("\n[%d image(s) not kept: the model refused the request]", n))
		}
	}
}

// finish records the end of a run and keeps its transcript.
func (c *Conversation) finish() {
	c.settle()
	c.phase = Idle
	if msgs := c.agent.State().Messages; len(msgs) > 0 {
		if msgs[0].Role == "system" {
			msgs = msgs[1:]
		}
		c.history = msgs
	}
}

// settle waits until the agent accepts a new run. Events are drained
// meanwhile: an agent can block on a subscriber that stopped reading.
func (c *Conversation) settle() {
	idle := make(chan struct{})
	go func() {
		c.agent.WaitForIdle()
		close(idle)
	}()
	for {
		select {
		case <-idle:
			return
		case <-c.sub.Events():
		}
	}
}

// Cancel asks an active or parked run to stop. Its end still arrives
// as an event.
func (c *Conversation) Cancel() { c.agent.Cancel() }

// Stop cancels an active or parked run and waits for it to end. It
// returns the run's end, and false when there was no run.
func (c *Conversation) Stop() (event.AgentDone, bool) {
	if c.phase == Idle {
		return event.AgentDone{}, false
	}
	c.agent.Cancel()
	for {
		if done, ok := (<-c.sub.Events()).(event.AgentDone); ok {
			c.ended(done)
			return done, true
		}
	}
}

// Close ends any run and releases the subscription. The caller closes
// the agent.
func (c *Conversation) Close() {
	c.Stop()
	c.sub.Close()
}

// Swap makes next the conversation's agent and keeps what was said,
// ending any run first. The caller closes the previous agent after.
func (c *Conversation) Swap(next *kit.Agent, system string) error {
	c.Close()
	c.system = system
	return c.attach(next)
}

// Clear forgets what was said, ending any run first.
func (c *Conversation) Clear() {
	c.Stop()
	c.history = nil
}

// LastAnswer is the agent's latest message to the person, for a run
// that has parked: only a finished run's event carries its answer.
func (c *Conversation) LastAnswer() string {
	msgs := c.agent.State().Messages
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" && msgs[i].Content != "" {
			return msgs[i].Content
		}
	}
	return ""
}
