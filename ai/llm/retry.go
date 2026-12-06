package llm

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

// RetryPolicy configures [WithRetry].
type RetryPolicy struct {
	// MaxAttempts caps the Stream calls, the first included.
	MaxAttempts int

	// BaseDelay is the wait before the first retry.
	BaseDelay time.Duration

	// MaxDelay caps a single wait; zero means uncapped.
	MaxDelay time.Duration

	// IsRetryable decides whether an error is worth another attempt.
	IsRetryable func(error) bool

	// OnRetry, when set, is called before each wait.
	OnRetry func(ctx context.Context, attempt int, wait time.Duration, err error)
}

// Validate reports a policy [WithRetry] refuses to run with.
func (p RetryPolicy) Validate() error {
	if p.MaxAttempts < 1 {
		return fmt.Errorf("llm.WithRetry: MaxAttempts must be >= 1 (got %d)", p.MaxAttempts)
	}
	return nil
}

// IsTemporary reports whether err may succeed if sent again.
func IsTemporary(err error) bool {
	if status, ok := errors.AsType[*StatusError](err); ok {
		return status.Temporary()
	}
	reported, ok := errors.AsType[*StreamError](err)
	return ok && reported.Temporary()
}

// WithRetry retries, under policy, a failure before any event.
func WithRetry(inner Provider, policy RetryPolicy) Provider {
	if err := policy.Validate(); err != nil {
		panic(err)
	}
	if policy.IsRetryable == nil {
		policy.IsRetryable = IsTemporary
	}
	policy.BaseDelay = max(0, policy.BaseDelay)
	if policy.MaxDelay <= 0 {
		policy.MaxDelay = math.MaxInt64
	}
	rp := &retryProvider{inner: inner, policy: policy}
	// Expose OutputCapEscalator only when inner implements it.
	if esc, ok := inner.(OutputCapEscalator); ok {
		return &escalatingRetryProvider{retryProvider: rp, OutputCapEscalator: esc}
	}
	return rp
}

// retryProvider retries inner's Stream per the policy; concurrency-safe.
type retryProvider struct {
	inner  Provider
	policy RetryPolicy
}

// escalatingRetryProvider is a retryProvider whose inner provider implements [OutputCapEscalator].
type escalatingRetryProvider struct {
	*retryProvider
	OutputCapEscalator
}

// Stream retries per policy, returning at the first event.
func (r *retryProvider) Stream(ctx context.Context, messages []Message, tools []ToolDef) (<-chan StreamEvent, error) {
	limit := r.policy.MaxDelay
	delay := r.policy.BaseDelay
	for attempt := 1; ; attempt++ {
		stream, err := r.attempt(ctx, messages, tools)
		if err == nil {
			return stream, nil
		}
		wait := min(delay, limit)
		if status, ok := errors.AsType[*StatusError](err); ok {
			wait = max(wait, status.RetryAfter)
		}
		if attempt == r.policy.MaxAttempts || !r.policy.IsRetryable(err) || wait > limit {
			// A stream failing at its first event is returned.
			if stream != nil {
				return stream, nil
			}
			return nil, err
		}
		if r.policy.OnRetry != nil {
			r.policy.OnRetry(ctx, attempt, wait, err)
		}
		if wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
			}
		}
		// ctx is checked after every wait, zero included.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Doubling stops at the cap.
		delay = min(delay, limit/2) * 2
	}
}

// attempt opens one stream and reads its first event.
func (r *retryProvider) attempt(ctx context.Context, messages []Message, tools []ToolDef) (<-chan StreamEvent, error) {
	ch, err := r.inner.Stream(ctx, messages, tools)
	if err != nil {
		return nil, err
	}
	select {
	case first, open := <-ch:
		if !open {
			return ch, nil
		}
		return prepend(ctx, first, ch), first.Err
	case <-ctx.Done():
		// The provider closes ch on its own.
		return ch, nil
	}
}

// prepend returns a stream of first followed by rest.
func prepend(ctx context.Context, first StreamEvent, rest <-chan StreamEvent) <-chan StreamEvent {
	out := make(chan StreamEvent, 1)
	out <- first
	go func() {
		defer close(out)
		for ev := range rest {
			if !trySend(ctx, out, ev) {
				return
			}
		}
	}()
	return out
}
