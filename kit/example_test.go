package kit_test

import (
	"context"
	"fmt"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmtest"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/event"
)

// Example builds an agent, follows its events and runs it once. A real
// program passes a provider from ai/llm and its tools in a Toolset.
func Example() {
	a, err := kit.New(kit.Config{Provider: llmtest.NewScripted(llmtest.Text("done"))})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer a.Close()
	sub, err := a.Subscribe(kit.SubscribeOptions{})
	if err != nil {
		fmt.Println(err)
		return
	}
	printed := make(chan struct{})
	go func() {
		defer close(printed)
		for ev := range sub.Events() {
			if token, ok := ev.(event.AgentToken); ok {
				fmt.Print(token.Text)
			}
		}
	}()

	_, err = a.Run(context.Background(), []llm.Message{{Role: "user", Content: "do the thing"}})
	a.Close() // ends the subscription, so the reader finishes
	<-printed
	fmt.Println()
	if err != nil {
		fmt.Println(err)
	}
	// Output: done
}
