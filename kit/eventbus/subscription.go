package eventbus

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/latebit-io/nib/kit/event"
)

// DropPolicy says how publication reacts to a full inbox.
type DropPolicy int

const (
	// DefaultPolicy is [Drop] for streaming events, [Block] for control.
	DefaultPolicy DropPolicy = iota

	// Block waits until the inbox accepts or delivery cancels.
	Block

	// Drop discards an event the inbox cannot accept immediately.
	Drop
)

// SubscribeOptions configures one subscription's buffer and backpressure.
type SubscribeOptions struct {
	// BufferSize is the inbox capacity.
	BufferSize int

	// OnStreamingFull controls delivery when a streaming event would block.
	OnStreamingFull DropPolicy

	// OnControlFull controls delivery when a control event would block.
	OnControlFull DropPolicy
}

// Subscription is one subscriber's view of a [Bus].
type Subscription struct {
	bus *Bus
	// Policies resolved from SubscribeOptions at Subscribe; never DefaultPolicy.
	streamingPolicy DropPolicy
	controlPolicy   DropPolicy

	inbox chan event.Event
	done  chan struct{}

	doneOnce  sync.Once
	closeOnce sync.Once
	deliverWG sync.WaitGroup
	drops     atomic.Int64
}

// Events returns the inbox channel.
func (s *Subscription) Events() <-chan event.Event {
	return s.inbox
}

// Drops returns the monotonic number of events discarded under [Drop].
func (s *Subscription) Drops() int64 {
	return s.drops.Load()
}

// Close unregisters the subscription and closes its inbox.
func (s *Subscription) Close() {
	s.bus.unsubscribe(s)
	s.signalDone()
	s.deliverWG.Wait()
	s.finishClose()
}

func (s *Subscription) policy(streaming bool) DropPolicy {
	if streaming {
		return s.streamingPolicy
	}
	return s.controlPolicy
}

// offer delivers or drops ev now; false means wait.
func (s *Subscription) offer(ev event.Event, streaming bool) bool {
	select {
	case s.inbox <- ev:
	case <-s.done:
	default:
		if s.policy(streaming) == Block {
			return false
		}
		s.drops.Add(1)
	}
	s.deliverWG.Done()
	return true
}

// wait delivers ev unless s closes or ctx ends.
func (s *Subscription) wait(ctx context.Context, ev event.Event) error {
	defer s.deliverWG.Done()
	select {
	case s.inbox <- ev:
		return nil
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Subscription) signalDone() {
	s.doneOnce.Do(func() { close(s.done) })
}

func (s *Subscription) finishClose() {
	s.closeOnce.Do(func() { close(s.inbox) })
}
