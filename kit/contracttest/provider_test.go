package contracttest

import (
	"context"
	"testing"

	"github.com/latebit-io/nib/ai/llm"
)

// happyProvider emits two token events, then a Done=true event.
type happyProvider struct{}

// Stream returns a closed channel preloaded with its events.
func (happyProvider) Stream(_ context.Context, _ []llm.Message, _ []llm.ToolDef) (<-chan llm.StreamEvent, error) {
	ch := make(chan llm.StreamEvent, 3)
	ch <- llm.StreamEvent{Token: "hello "}
	ch <- llm.StreamEvent{Token: "world"}
	ch <- llm.StreamEvent{Done: true}
	close(ch)
	return ch, nil
}

// TestProvider_HappyImplementationPasses checks the fixture passes a conforming provider.
func TestProvider_HappyImplementationPasses(t *testing.T) {
	Provider(t, func() llm.Provider { return happyProvider{} })
}
