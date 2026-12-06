package contracttest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/latebit-io/nib/ai/llm"
)

// Provider runs the [llm.Provider] contract suite against ctor's providers.
func Provider(t *testing.T, ctor func() llm.Provider) {
	t.Helper()
	if ctor == nil {
		t.Fatal("contracttest.Provider: ctor must be non-nil")
	}

	t.Run("ChannelEmitsDoneAndCloses", func(t *testing.T) {
		t.Parallel()
		p := ctor()
		ch, err := p.Stream(context.Background(), nil, nil)
		if err != nil {
			t.Fatalf("contract: Stream returned unexpected error on happy path: %v", err)
		}
		if ch == nil {
			t.Fatal("contract: Stream returned nil channel without error")
		}
		evs := drain(t, ch, 2*time.Second)
		if len(evs) == 0 {
			t.Fatal("contract: stream closed without emitting any events")
		}
		if !evs[len(evs)-1].Done {
			t.Fatalf("contract: last emitted event must have Done=true (got %+v)", evs[len(evs)-1])
		}
	})

	t.Run("NoEventsAfterDone", func(t *testing.T) {
		t.Parallel()
		p := ctor()
		ch, err := p.Stream(context.Background(), nil, nil)
		if err != nil {
			t.Fatalf("contract: Stream returned unexpected error: %v", err)
		}
		evs := drain(t, ch, 2*time.Second)
		for i, ev := range evs {
			if ev.Done && i != len(evs)-1 {
				t.Fatalf("contract: Done=true emitted at index %d but %d more events followed", i, len(evs)-i-1)
			}
		}
	})

	t.Run("ChannelClosesOnCtxCancel", func(t *testing.T) {
		t.Parallel()
		p := ctor()
		ctx, cancel := context.WithCancel(context.Background())
		ch, err := p.Stream(ctx, nil, nil)
		if err != nil {
			t.Fatalf("contract: Stream returned unexpected error: %v", err)
		}
		cancel()
		// Drains until the channel closes, within two seconds.
		deadline := time.After(2 * time.Second)
		for {
			select {
			case _, ok := <-ch:
				if !ok {
					return
				}
			case <-deadline:
				t.Fatal("contract: channel did not close within 2s after ctx cancel")
			}
		}
	})

	t.Run("ConcurrentStreamCallsSafe", func(t *testing.T) {
		t.Parallel()
		p := ctor()
		const n = 4
		var wg sync.WaitGroup
		wg.Add(n)
		errs := make(chan error, n)
		for range n {
			go func() {
				defer wg.Done()
				ch, err := p.Stream(context.Background(), nil, nil)
				if err != nil {
					errs <- err
					return
				}
				// Drains the stream to its close.
				for range ch {
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("contract: concurrent Stream call errored: %v", err)
			}
		}
	})

	t.Run("TruncatedImpliesDone", func(t *testing.T) {
		t.Parallel()
		// Checks that any Truncated=true event is also Done.
		p := ctor()
		ch, err := p.Stream(context.Background(), nil, nil)
		if err != nil {
			t.Fatalf("contract: Stream returned unexpected error: %v", err)
		}
		evs := drain(t, ch, 2*time.Second)
		for _, ev := range evs {
			if ev.Truncated && !ev.Done {
				t.Fatalf("contract: Truncated=true event must also have Done=true (got %+v)", ev)
			}
		}
	})
}

// drain reads ch until close, failing t on timeout.
func drain(t *testing.T, ch <-chan llm.StreamEvent, timeout time.Duration) []llm.StreamEvent {
	t.Helper()
	out := make([]llm.StreamEvent, 0, 8)
	deadline := time.After(timeout)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, ev)
		case <-deadline:
			t.Fatalf("contract: provider did not close channel within %s (drained %d events so far)", timeout, len(out))
			return out
		}
	}
}
