package kit

import (
	"github.com/latebit-io/nib/kit/event"
	"github.com/latebit-io/nib/kit/eventbus"
)

// DropPolicy is the bus's action on a full inbox.
type DropPolicy int

const (
	// DefaultPolicy is [Drop] for streaming events, [Block] for control.
	DefaultPolicy = DropPolicy(eventbus.DefaultPolicy)

	// Block waits until the subscriber inbox accepts the event.
	Block = DropPolicy(eventbus.Block)

	// Drop discards an event the inbox cannot accept immediately.
	Drop = DropPolicy(eventbus.Drop)
)

// SubscribeOptions configures one subscription's inbox and backpressure.
type SubscribeOptions struct {
	// BufferSize is the subscriber inbox capacity.
	BufferSize int

	// OnStreamingFull controls delivery when a streaming event would block.
	OnStreamingFull DropPolicy

	// OnControlFull controls delivery for every other event.
	OnControlFull DropPolicy
}

// Subscription is one subscriber's view of the event stream.
type Subscription struct {
	inner *eventbus.Subscription
}

// Events returns the subscription inbox.
func (s *Subscription) Events() <-chan event.Event {
	return s.inner.Events()
}

// Drops returns the monotonic number of events discarded under [Drop].
func (s *Subscription) Drops() int64 {
	return s.inner.Drops()
}

// Close unregisters and releases the subscription.
func (s *Subscription) Close() {
	s.inner.Close()
}

func toEventBusOptions(opts SubscribeOptions) eventbus.SubscribeOptions {
	return eventbus.SubscribeOptions{
		BufferSize:      opts.BufferSize,
		OnStreamingFull: eventbus.DropPolicy(opts.OnStreamingFull),
		OnControlFull:   eventbus.DropPolicy(opts.OnControlFull),
	}
}

func isStreamingEvent(ev event.Event) bool {
	switch ev.(type) {
	case event.AgentToken, event.AgentThought, event.AgentTurnUsage:
		return true
	default:
		return false
	}
}
