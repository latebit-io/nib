package eventbus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/latebit-io/nib/kit/event"
)

const defaultBufferSize = 64

var (
	// ErrClosed reports Subscribe or PublishContext on a closed bus.
	ErrClosed = errors.New("eventbus: closed")

	// ErrInvalidPolicy reports subscription options with an unsupported delivery policy.
	ErrInvalidPolicy = errors.New("eventbus: invalid drop policy")
)

// IsStreaming classifies high-volume events whose loss is recoverable.
type IsStreaming func(event.Event) bool

// Bus synchronously fans published events out to independent subscribers.
type Bus struct {
	mu          sync.Mutex
	subscribers []*Subscription
	isStreaming IsStreaming
	closed      bool
}

// New returns an empty Bus classifying events with isStreaming.
func New(isStreaming IsStreaming) *Bus {
	if isStreaming == nil {
		isStreaming = func(event.Event) bool { return false }
	}
	return &Bus{isStreaming: isStreaming}
}

// Subscribe registers a subscriber for events published afterwards.
func (b *Bus) Subscribe(opts SubscribeOptions) (*Subscription, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, ErrClosed
	}
	if err := opts.validate(); err != nil {
		return nil, err
	}
	if opts.BufferSize <= 0 {
		opts.BufferSize = defaultBufferSize
	}
	sub := &Subscription{
		bus:             b,
		streamingPolicy: opts.OnStreamingFull.resolve(Drop),
		controlPolicy:   opts.OnControlFull.resolve(Block),
		inbox:           make(chan event.Event, opts.BufferSize),
		done:            make(chan struct{}),
	}

	b.subscribers = append(b.subscribers, sub)
	return sub, nil
}

// Publish delivers ev to every current subscriber.
func (b *Bus) Publish(ev event.Event) {
	_ = b.PublishContext(context.Background(), ev) // publish error dropped
}

// PublishContext is [Bus.Publish] with Block sends bounded by ctx.
func (b *Bus) PublishContext(ctx context.Context, ev event.Event) error {
	streaming, closed := b.classify(ev)
	if closed {
		return ErrClosed
	}
	subs, closed := b.snapshot()
	if closed {
		return ErrClosed
	}

	// Inboxes with room take ev; full Block ones wait.
	var full []*Subscription
	for _, sub := range subs {
		if !sub.offer(ev, streaming) {
			full = append(full, sub)
		}
	}
	if len(full) == 0 {
		return nil
	}
	// wait can only fail with ctx.Err(), so one flag suffices.
	var (
		wg       sync.WaitGroup
		deadline atomic.Bool
	)
	for _, sub := range full {
		wg.Go(func() {
			if sub.wait(ctx, ev) != nil {
				deadline.Store(true)
			}
		})
	}
	wg.Wait()
	if deadline.Load() {
		return ctx.Err()
	}
	return nil
}

// SubscriberCount returns the number of live subscriptions.
func (b *Bus) SubscriberCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subscribers)
}

// Close stops publication and closes every current subscription.
func (b *Bus) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	subs := b.subscribers
	b.subscribers = nil
	b.mu.Unlock()

	for _, sub := range subs {
		sub.signalDone()
	}
	for _, sub := range subs {
		sub.deliverWG.Wait()
	}
	for _, sub := range subs {
		sub.finishClose()
	}
}

func (b *Bus) classify(ev event.Event) (bool, bool) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return false, true
	}
	classifier := b.isStreaming
	b.mu.Unlock()
	return classifier(ev), false
}

// snapshot returns live subscribers, each with a delivery counted.
func (b *Bus) snapshot() (subs []*Subscription, closed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, true
	}
	subs = slices.Clone(b.subscribers)
	// Counts each delivery while holding the registry lock.
	for _, sub := range subs {
		sub.deliverWG.Add(1)
	}
	return subs, false
}

func (b *Bus) unsubscribe(sub *Subscription) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if i := slices.Index(b.subscribers, sub); i >= 0 {
		b.subscribers = slices.Delete(b.subscribers, i, i+1)
	}
}

func (o SubscribeOptions) validate() error {
	if !o.OnStreamingFull.valid() {
		return fmt.Errorf("%w: OnStreamingFull=%d", ErrInvalidPolicy, o.OnStreamingFull)
	}
	if !o.OnControlFull.valid() {
		return fmt.Errorf("%w: OnControlFull=%d", ErrInvalidPolicy, o.OnControlFull)
	}
	return nil
}

func (p DropPolicy) valid() bool {
	return p >= DefaultPolicy && p <= Drop
}

// resolve maps DefaultPolicy to the event class's default.
func (p DropPolicy) resolve(def DropPolicy) DropPolicy {
	if p == DefaultPolicy {
		return def
	}
	return p
}
