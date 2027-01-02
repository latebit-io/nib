package conversation

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmtest"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/event"
)

// untilDone observes events until the run ends or waits.
func untilDone(t *testing.T, c *Conversation) event.AgentDone {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-c.sub.Events():
			c.Observe(ev)
			switch done := ev.(type) {
			case event.AgentDone:
				return done
			case event.AgentWaiting:
				return event.AgentDone{}
			}
		case <-deadline:
			t.Fatal("the run did not end")
		}
	}
}

// TestSend_RefusedImagesAreNotKept checks a refusal drops the transcript's images.
func TestSend_RefusedImagesAreNotKept(t *testing.T) {
	after := llmtest.NewScripted(llmtest.Text("ok"))
	refusal := &llm.StatusError{Provider: "test", StatusCode: 400, Detail: "this model takes no images"}
	ag, err := kit.New(kit.Config{Provider: llmtest.FailingFirst(1, refusal, after), SystemPrompt: "sys"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ag.Close)
	c, err := New(ag, "sys")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	shot := llm.Image{MediaType: "image/png", Data: []byte("PNG")}
	if err := c.Send(ctx, "what is this?", shot); err != nil {
		t.Fatal(err)
	}
	if done := untilDone(t, c); done.Reason != event.EndError {
		t.Fatalf("the run ended %s; want an error", done.Reason)
	}
	if err := c.Send(ctx, "and now?"); err != nil {
		t.Fatal(err)
	}
	untilDone(t, c)
	reqs := after.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests after the failure = %d; want 1", len(reqs))
	}
	for _, m := range reqs[0].Messages {
		if len(m.Images) > 0 {
			t.Errorf("the next request still carries the refused image in %+v", m)
		}
		if m.Role == "user" && strings.HasPrefix(m.Content, "what is this?") && !strings.Contains(m.Content, "image(s) not kept: the model refused") {
			t.Errorf("the earlier message = %q; want it to say the image was not kept", m.Content)
		}
	}
}

// TestSend_ImagesSurviveOtherFailures checks other failures keep the images.
func TestSend_ImagesSurviveOtherFailures(t *testing.T) {
	for name, failure := range map[string]error{
		"connection": errors.New("connection reset"),
		"quota":      &llm.StatusError{StatusCode: 429, Code: "insufficient_quota"},
		"no access":  &llm.StatusError{StatusCode: 403},
	} {
		t.Run(name, func(t *testing.T) { imagesKeptAfter(t, failure) })
	}
}

// imagesKeptAfter checks a run failing with failure keeps images.
func imagesKeptAfter(t *testing.T, failure error) {
	t.Helper()
	after := llmtest.NewScripted(llmtest.Text("ok"))
	ag, err := kit.New(kit.Config{Provider: llmtest.FailingFirst(1, failure, after), SystemPrompt: "sys"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ag.Close)
	c, err := New(ag, "sys")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := c.Send(ctx, "what is this?", llm.Image{MediaType: "image/png", Data: []byte("PNG")}); err != nil {
		t.Fatal(err)
	}
	untilDone(t, c)
	if err := c.Send(ctx, "try again"); err != nil {
		t.Fatal(err)
	}
	untilDone(t, c)
	reqs := after.Requests()
	if len(reqs) != 1 || !slices.ContainsFunc(reqs[0].Messages, func(m llm.Message) bool { return len(m.Images) == 1 }) {
		t.Errorf("the retry was sent %+v; want the picture still in it", reqs)
	}
}

// TestSend_ImagesFromAnEarlierTurnAreDropped checks a refusal drops earlier turns' images.
func TestSend_ImagesFromAnEarlierTurnAreDropped(t *testing.T) {
	after := llmtest.NewScripted(llmtest.Text("ok"))
	quota := &llm.StatusError{StatusCode: 429}
	refusal := &llm.StatusError{StatusCode: 400, Detail: "image too large"}
	ag, err := kit.New(kit.Config{Provider: llmtest.FailingFirst(1, quota, llmtest.FailingFirst(1, refusal, after)), SystemPrompt: "sys"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ag.Close)
	c, err := New(ag, "sys")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, send := range []func() error{
		func() error { return c.Send(ctx, "look", llm.Image{MediaType: "image/png", Data: []byte("PNG")}) },
		func() error { return c.Send(ctx, "again") },
		func() error { return c.Send(ctx, "and now?") },
	} {
		if err := send(); err != nil {
			t.Fatal(err)
		}
		untilDone(t, c)
	}
	reqs := after.Requests()
	if len(reqs) != 1 || slices.ContainsFunc(reqs[0].Messages, func(m llm.Message) bool { return len(m.Images) > 0 }) {
		t.Errorf("after the refusal the request was %+v; want no image in it", reqs)
	}
}

// TestCatchUp_ClosedAgent checks a closed agent's events end.
func TestCatchUp_ClosedAgent(t *testing.T) {
	ag, err := kit.New(kit.Config{Provider: llmtest.NewScripted()})
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(ag, "")
	if err != nil {
		t.Fatal(err)
	}
	ag.Close()
	c.CatchUp()
	if c.Events() != nil {
		t.Error("the closed inbox is still read")
	}
}
