package command

import "context"

// Session is what a [HandlerCommand] may do during dispatch.
type Session interface {
	// Display renders text without involving the LLM.
	Display(text string)

	// SubmitPrompt submits text to the agent as typed input.
	SubmitPrompt(ctx context.Context, text string) error
}
