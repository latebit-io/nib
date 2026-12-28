// Package conversation carries one conversation across an agent's runs.
package conversation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/event"
)

// eventBuffer is the subscription inbox's size, in events.
const eventBuffer = 256

// MaxStopContinuations caps stop-hook continuations between the person's messages.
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

// Conversation is one agent's transcript; only Flush is concurrency-safe.
type Conversation struct {
	agent   atomic.Pointer[kit.Agent]
	system  string // the agent's system prompt, resent with each run
	sub     *kit.Subscription
	events  <-chan event.Event // sub's inbox; nil once it is closed
	history []llm.Message      // the conversation so far, without the system message
	phase   Phase
	// continued counts stop-hook messages since the person spoke.
	continued int
}

// New returns a conversation subscribed to agent's events.
func New(agent *kit.Agent, system string) (*Conversation, error) {
	c := &Conversation{system: system}
	if err := c.attach(agent); err != nil {
		return nil, err
	}
	return c, nil
}

// attach subscribes to agent and makes it the conversation's agent.
func (c *Conversation) attach(agent *kit.Agent) error {
	// A frontend that falls behind holds the agent up.
	sub, err := agent.Subscribe(kit.SubscribeOptions{BufferSize: eventBuffer, OnStreamingFull: kit.Block})
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	c.agent.Store(agent)
	c.sub, c.events = sub, sub.Events()
	return nil
}

// Events is the agent's event channel, replaced by Swap.
func (c *Conversation) Events() <-chan event.Event { return c.events }

// Flush waits until [Conversation.Events] holds every event sent before.
func (c *Conversation) Flush(ctx context.Context) error {
	// A closed agent sends nothing more.
	if err := c.agent.Load().Flush(ctx); !errors.Is(err, kit.ErrClosed) {
		return err
	}
	return nil
}

// Phase returns where the conversation is.
func (c *Conversation) Phase() Phase { return c.phase }

// Agent returns the agent the conversation is with now.
func (c *Conversation) Agent() *kit.Agent { return c.agent.Load() }

// Send starts a run or answers a parked one.
func (c *Conversation) Send(ctx context.Context, text string, images ...llm.Image) error {
	if c.phase == Idle {
		return c.start(ctx, text, images)
	}
	if !c.Reply(ctx, text, images...) {
		return errors.New("the agent did not take the reply")
	}
	return nil
}

// Reply offers text to a run and reports acceptance.
func (c *Conversation) Reply(ctx context.Context, text string, images ...llm.Image) bool {
	if !c.agent.Load().ReplyMessage(ctx, llm.Message{Content: text, Images: images}) {
		return false
	}
	c.phase = Running
	return true
}

// start begins a run with history, text and images.
func (c *Conversation) start(ctx context.Context, text string, images []llm.Image) error {
	msgs := make([]llm.Message, 0, len(c.history)+2)
	if c.system != "" {
		msgs = append(msgs, llm.Message{Role: "system", Content: c.system})
	}
	msgs = append(msgs, c.history...)
	msgs = append(msgs, llm.Message{Role: "user", Content: text, Images: images})
	if err := c.agent.Load().PromptWithMessages(ctx, msgs); err != nil {
		return err
	}
	c.phase = Running
	return nil
}

// Observe updates phase and transcript; nil means Events is closed.
func (c *Conversation) Observe(ev event.Event) {
	switch done := ev.(type) {
	case nil:
		c.events = nil
	case event.AgentWaiting:
		c.phase = Waiting
	case event.AgentDone:
		c.ended(done)
	}
}

// CatchUp observes the events nobody has read yet.
func (c *Conversation) CatchUp() { c.Drain(func(event.Event) {}) }

// Drain observes each delivered event, then hands it to handle.
func (c *Conversation) Drain(handle func(event.Event)) {
	for {
		select {
		case ev := <-c.events:
			c.Observe(ev)
			handle(ev)
		default:
			return
		}
	}
}

// PersonSpoke starts the count of stop-hook messages again.
func (c *Conversation) PersonSpoke() { c.continued = 0 }

// Continue sends what stop returns, up to MaxStopContinuations times.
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

// ContinueNote returns the person's note about a hook's message.
func ContinueNote(sent string) string {
	return "(a hook asks the agent to go on: " + strings.Join(strings.Fields(sent), " ") + ")"
}

// ended records a run's end; a refusal drops images.
func (c *Conversation) ended(done event.AgentDone) {
	c.finish()
	if refusedRequest(done) {
		c.dropImages()
	}
}

// refusals are statuses and error types of refused requests.
var refusals = []string{"400", "413", "invalid_request_error", "request_too_large"}

// refusedRequest reports whether the provider refused the run's request.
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

// dropImages removes the transcript's images, leaving a note.
func (c *Conversation) dropImages() {
	for i := range c.history {
		if n := len(c.history[i].Images); n > 0 {
			c.history[i].Images = nil
			c.history[i].Content = strings.TrimSpace(c.history[i].Content + fmt.Sprintf("\n[%d image(s) not kept: the model refused the request]", n))
		}
	}
}

// finish records a run's end and keeps its transcript.
func (c *Conversation) finish() {
	c.settle()
	c.phase = Idle
	if msgs := c.agent.Load().State().Messages; len(msgs) > 0 {
		if msgs[0].Role == "system" {
			msgs = msgs[1:]
		}
		c.history = msgs
	}
}

// settle waits for the agent to idle, draining events.
func (c *Conversation) settle() {
	idle := make(chan struct{})
	go func() {
		c.agent.Load().WaitForIdle()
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

// Cancel asks an active or parked run to stop.
func (c *Conversation) Cancel() { c.agent.Load().Cancel() }

// Stop cancels the run, waits, and returns its end.
func (c *Conversation) Stop() (event.AgentDone, bool) {
	if c.phase == Idle {
		return event.AgentDone{}, false
	}
	c.agent.Load().Cancel()
	for {
		if done, ok := (<-c.sub.Events()).(event.AgentDone); ok {
			c.ended(done)
			return done, true
		}
	}
}

// Close ends the run and subscription, not the agent.
func (c *Conversation) Close() {
	c.Stop()
	c.sub.Close()
}

// Swap makes next the agent, keeping the transcript.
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

// LastAnswer is the agent's latest message to the person.
func (c *Conversation) LastAnswer() string {
	msgs := c.agent.Load().State().Messages
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" && msgs[i].Content != "" {
			return msgs[i].Content
		}
	}
	return ""
}
