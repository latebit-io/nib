package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/latebit-io/nib/agent/event"
	"github.com/latebit-io/nib/ai/llm"
)

// errProviderClosedEarly reports a stream closed before Done, ctx live.
var errProviderClosedEarly = errors.New("agent: provider closed stream before completion")

// ErrTruncated is the error of an unhandled truncated run.
var ErrTruncated = errors.New("agent: provider truncated response")

// errLoopExited reports the run goroutine exited without loop returning.
var errLoopExited = errors.New("agent: run goroutine exited before the loop returned")

// runLoop is the per-run goroutine: AgentStart, [Agent.loop], then cleanup.
func (a *Agent) runLoop(ctx context.Context, oneShot bool, result chan<- runResult, previous <-chan struct{}) {
	// Waits for the previous run's AgentEnd, unbounded by ctx.
	<-previous
	a.send(ctx, event.AgentStart{})
	var end event.AgentEnd
	defer func() {
		// A panic fails the run; no reason means Goexit.
		if r := recover(); r != nil {
			end.Reason = a.endOn(ctx, recovered("run", r))
		} else if end.Reason == "" {
			end.Reason = a.endOn(ctx, errLoopExited)
		}
		a.cleanupRun(ctx, end, result)
	}()
	end.Reason = a.loop(ctx, &end, oneShot)
}

// loop runs turns until the run ends, returning why.
func (a *Agent) loop(ctx context.Context, end *event.AgentEnd, oneShot bool) event.EndReason {
	// turnsSinceInput is what [Options.MaxTurns] caps; replies reset it.
	turnsSinceInput := 0
	// truncations counts cut-off responses in a row, for the hook.
	truncations := 0
	for {
		if ctx.Err() != nil {
			return event.EndAborted
		}

		// The cap fires only between complete turns.
		if a.maxTurns > 0 && turnsSinceInput >= a.maxTurns {
			a.send(ctx, event.MaxTurnsReached{Turns: turnsSinceInput})
			return a.closeAtCap(ctx, end, truncations)
		}

		result, err := a.turn(ctx, end, a.toolDefs)
		if err != nil {
			return a.endOn(ctx, err)
		}
		turnsSinceInput++
		assistant := result.Assistant
		a.appendMessage(assistant)
		a.send(ctx, event.TurnEnd{Message: assistant})

		if result.Truncated {
			truncations++
			retry, err := a.handleTruncation(ctx, assistant, truncations)
			if err != nil {
				return a.endOn(ctx, err)
			}
			if !retry {
				return event.EndTruncated
			}
			continue
		}
		truncations = 0

		if len(assistant.ToolCalls) > 0 {
			batchTerminate, err := a.executeToolCalls(ctx, assistant.ToolCalls)
			if err != nil {
				return a.endOn(ctx, err)
			}
			if batchTerminate {
				return stopped(ctx, event.EndTerminated)
			}
			continue
		}

		// No tool calls: try steering, then follow-up, then park.
		steering, err := a.callSteering(ctx)
		if err != nil {
			return a.endOn(ctx, fmt.Errorf("SteeringMessages: %w", err))
		}
		if len(steering) > 0 {
			a.appendMessages(steering)
			continue
		}

		followup, err := a.callFollowUp(ctx)
		if err != nil {
			return a.endOn(ctx, fmt.Errorf("FollowUpMessages: %w", err))
		}
		if len(followup) > 0 {
			a.appendMessages(followup)
			continue
		}

		// A one-shot run with nothing queued is complete.
		if oneShot {
			return stopped(ctx, event.EndCompleted)
		}

		parked, err := a.callBeforePark(ctx)
		if err != nil {
			return a.endOn(ctx, fmt.Errorf("BeforePark: %w", err))
		}
		a.send(ctx, parked)

		input, ok := a.awaitReply(ctx)
		if !ok {
			return event.EndAborted
		}
		a.appendMessage(input)
		// User input resets the turn count and final text.
		turnsSinceInput = 0
		end.FinalText = ""
	}
}

// turn runs one LLM turn, recording usage and text.
func (a *Agent) turn(ctx context.Context, end *event.AgentEnd, tools []llm.ToolDef) (turnResult, error) {
	msgs, err := a.transformContext(ctx)
	if err != nil {
		return turnResult{}, fmt.Errorf("TransformContext: %w", err)
	}
	a.send(ctx, event.TurnStart{})

	usage := &end.Usage
	result, err := a.processTurn(ctx, msgs, tools, usage.Turns+1)
	// A turn broken mid-stream still sets the final text.
	if text := result.Assistant.Content; text != "" {
		end.FinalText = text
	}
	if err != nil {
		return result, err
	}

	usage.Turns++
	usage.ToolCalls += len(result.Assistant.ToolCalls)
	if u := result.Usage; u != nil {
		usage.PromptTokens += u.PromptTokens
		usage.CompletionTokens += u.CompletionTokens
		usage.CachedTokens += u.CachedTokens
		usage.CacheWriteTokens += u.CacheWriteTokens
	}
	return result, nil
}

// closeAtCap ends a run stopped by the turn cap.
func (a *Agent) closeAtCap(ctx context.Context, end *event.AgentEnd, truncations int) event.EndReason {
	if a.hooks.OnMaxTurns == nil {
		return stopped(ctx, event.EndMaxTurns)
	}
	msgs, err := a.hooks.OnMaxTurns(ctx)
	if err != nil {
		return a.endOn(ctx, fmt.Errorf("OnMaxTurns: %w", err))
	}
	if len(msgs) == 0 {
		return stopped(ctx, event.EndMaxTurns)
	}
	a.appendMessages(msgs)

	result, err := a.turn(ctx, end, nil)
	if err != nil {
		return a.endOn(ctx, err)
	}
	// Made-up tool calls are not run; settle answers them.
	a.appendMessage(result.Assistant)
	a.send(ctx, event.TurnEnd{Message: result.Assistant})
	if result.Truncated {
		// The hook is told; its retry request is ignored.
		if _, err := a.handleTruncation(ctx, result.Assistant, truncations+1); err != nil {
			return a.endOn(ctx, err)
		}
		return event.EndTruncated
	}
	return stopped(ctx, event.EndMaxTurns)
}

// turnResult bundles the per-turn outcomes [processTurn] computes.
type turnResult struct {
	// Assistant is the finalized message; on error, streamed text.
	Assistant llm.Message
	// Truncated mirrors the provider's terminal-event Truncated flag.
	Truncated bool
	// Usage is the provider-reported usage; nil when it reported none.
	Usage *llm.Usage
}

// stopped returns reason, or EndAborted when ctx was cancelled.
func stopped(ctx context.Context, reason event.EndReason) event.EndReason {
	if ctx.Err() != nil {
		return event.EndAborted
	}
	return reason
}

// recovered logs a panic's stack and returns an error.
func recovered(where string, r any) error {
	slog.Error("agent: recovered panic", "where", where, "panic", r, "stack", string(debug.Stack()))
	return fmt.Errorf("agent: panic in %s: %v", where, r)
}

// endOn emits err as EndError; cancelled runs return EndAborted.
func (a *Agent) endOn(ctx context.Context, err error) event.EndReason {
	if ctx.Err() != nil {
		return event.EndAborted
	}
	a.emitError(ctx, err)
	return event.EndError
}

// processTurn streams one turn and returns its finalized message.
func (a *Agent) processTurn(ctx context.Context, msgs []llm.Message, tools []llm.ToolDef, turn int) (turnResult, error) {
	a.send(ctx, event.MessageStart{})

	a.setStreaming(true)
	ch, err := a.provider.Stream(ctx, msgs, tools)
	if err != nil {
		a.setStreaming(false)
		return turnResult{}, fmt.Errorf("provider.Stream: %w", err)
	}

	var (
		content   strings.Builder
		toolCalls []llm.ToolCall
		usage     *llm.Usage
		truncated bool
	)
	// broken ends the turn on err, keeping streamed text.
	broken := func(err error) (turnResult, error) {
		a.setStreaming(false)
		return turnResult{Assistant: llm.Message{Role: "assistant", Content: content.String()}}, err
	}

	for {
		select {
		case <-ctx.Done():
			return broken(ctx.Err())
		case ev, ok := <-ch:
			if !ok {
				if err := ctx.Err(); err != nil {
					return broken(err)
				}
				return broken(errProviderClosedEarly)
			}
			if ev.Err != nil {
				// A provider-side failure ends the turn with its cause.
				return broken(ev.Err)
			}
			if ev.Thinking != "" {
				a.send(ctx, event.ThinkingUpdate{Delta: ev.Thinking})
			}
			if ev.Token != "" {
				content.WriteString(ev.Token)
				a.send(ctx, event.MessageUpdate{Delta: ev.Token})
			}
			if !ev.Done {
				continue
			}
			toolCalls = distinct(ev.ToolCalls)
			usage = ev.Usage
			truncated = ev.Truncated
			a.setStreaming(false)

			assistant := llm.Message{Role: "assistant", Content: content.String()}
			if len(toolCalls) > 0 {
				assistant.ToolCalls = toolCalls
			}
			// The provider's reasoning trace is carried on the message.
			assistant.Reasoning = ev.Reasoning
			a.send(ctx, event.MessageEnd{Message: assistant})
			a.emitTurnUsage(ctx, usage, len(toolCalls), turn)

			return turnResult{Assistant: assistant, Truncated: truncated, Usage: usage}, nil
		}
	}
}

// distinct renames repeated call IDs; empty ones stay empty.
func distinct(calls []llm.ToolCall) []llm.ToolCall {
	calls = slices.Clone(calls)
	seen := make(map[string]bool, len(calls))
	for i := range calls {
		id := calls[i].ID
		for n := 2; id != "" && seen[id]; n++ {
			id = calls[i].ID + "_" + strconv.Itoa(n)
		}
		calls[i].ID, seen[id] = id, true
	}
	return calls
}

// handleTruncation asks [Hooks.OnTruncated] whether to retry, appending its messages.
func (a *Agent) handleTruncation(ctx context.Context, assistant llm.Message, consecutive int) (retry bool, err error) {
	if a.hooks.OnTruncated == nil {
		a.emitError(ctx, ErrTruncated)
		return false, nil
	}
	res, hookErr := a.hooks.OnTruncated(ctx, TruncationInput{
		Assistant:   assistant,
		ToolCalls:   assistant.ToolCalls,
		Consecutive: consecutive,
	})
	if hookErr != nil {
		return false, fmt.Errorf("OnTruncated: %w", hookErr)
	}
	if len(res.Messages) > 0 {
		a.appendMessages(res.Messages)
	}
	return res.Retry, nil
}

// maxParallelTools bounds the calls of one segment executing concurrently.
const maxParallelTools = 8

// executeToolCalls runs the batch, reporting whether every result terminates.
func (a *Agent) executeToolCalls(ctx context.Context, calls []llm.ToolCall) (bool, error) {
	if len(calls) == 0 {
		return false, nil
	}

	a.setPendingToolCalls(calls)
	defer a.clearPendingToolCalls()

	allTerminate := true
	for len(calls) > 0 {
		// Consecutive admitted calls run together; any other runs alone.
		n := 0
		for n < len(calls) && a.parallel[calls[n].Function.Name] {
			n++
		}
		n = max(n, 1)
		terminate, err := a.executeSegment(ctx, calls[:n])
		if err != nil {
			return false, err
		}
		allTerminate = allTerminate && terminate
		calls = calls[n:]
	}
	return allTerminate, nil
}

// executeSegment runs BeforeToolCall per call, the tools, then AfterToolCall.
func (a *Agent) executeSegment(ctx context.Context, calls []llm.ToolCall) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	results := make([]ToolResult, len(calls))
	run := make([]bool, len(calls))
	rewritten := false
	for i, call := range calls {
		a.send(ctx, event.ToolStart{CallID: call.ID, Name: call.Function.Name, Args: call.Function.Arguments})
		var err error
		var args *string
		if results[i], run[i], args, err = a.beforeTool(ctx, call); err != nil {
			return false, err
		}
		if args != nil {
			// Rewritten arguments go on a copy of calls.
			if !rewritten {
				calls, rewritten = slices.Clone(calls), true
			}
			calls[i].Function.Arguments = *args
		}
	}

	allTerminate := true
	var failed error
	settled := make([]bool, len(calls)) // the call's hook has run
	kept := make([]bool, len(calls))    // and left a result to record
	next := 0                           // first call not yet in the transcript
	finish := func(i int) {
		call := calls[i]
		result, terminate, err := a.afterTool(ctx, call, results[i])
		settled[i], kept[i], results[i] = true, err == nil, result
		for ; next < len(calls) && settled[next]; next++ {
			if kept[next] {
				a.appendMessage(llm.Message{Role: "tool", ToolCallID: calls[next].ID, Content: results[next].Content, Images: results[next].images()})
			}
		}
		if err != nil {
			// The failed call's result is withheld; others keep theirs.
			failed = cmp.Or(failed, err)
			return
		}
		allTerminate = allTerminate && terminate
		a.send(ctx, event.ToolEnd{CallID: call.ID, Name: call.Function.Name, Args: call.Function.Arguments, Result: result.Content, IsError: result.IsError})
	}

	// After a cancel, calls that ran keep their results.
	cancelled := a.runTools(ctx, calls, run, results, finish)
	return allTerminate, cmp.Or(failed, cancelled)
}

// runTools runs marked calls concurrently, calling finish for each.
func (a *Agent) runTools(ctx context.Context, calls []llm.ToolCall, run []bool, results []ToolResult, finish func(i int)) error {
	completed := make(chan int, len(calls))
	running := 0
	defer func() {
		for ; running > 0; running-- {
			finish(<-completed)
		}
	}()
	for i, call := range calls {
		if !run[i] {
			finish(i) // blocked by its hook: the result is already there
			continue
		}
		for running == maxParallelTools {
			select {
			case done := <-completed:
				running--
				finish(done)
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(calls) == 1 {
			results[i] = a.runTool(ctx, call)
			finish(i)
			return nil
		}
		running++
		go func() {
			// A tool that exits its goroutine is still counted.
			defer func() { completed <- i }()
			results[i] = a.runTool(ctx, call)
		}()
	}
	return nil
}

// unfinishedToolResult answers a tool call the run left unrecorded.
const unfinishedToolResult = "Error: no result was recorded for this tool call: the run ended first. The tool may or may not have run."

// settle answers the last assistant message's open tool calls.
func (a *Agent) settle() {
	a.mu.Lock()
	defer a.mu.Unlock()

	answered := make(map[string]int) // results per ID
	for i, m := range slices.Backward(a.messages) {
		switch m.Role {
		case "tool":
			answered[m.ToolCallID]++
		case "assistant":
			// Results go right after the ones already there.
			at := i + 1
			for at < len(a.messages) && a.messages[at].Role == "tool" {
				at++
			}
			var open []llm.Message
			for _, call := range m.ToolCalls {
				if answered[call.ID]--; answered[call.ID] < 0 {
					open = append(open, llm.Message{Role: "tool", ToolCallID: call.ID, Content: unfinishedToolResult})
				}
			}
			a.messages = slices.Insert(a.messages, at, open...)
			return
		}
	}
}

// beforeTool runs BeforeToolCall and returns its block or arguments.
func (a *Agent) beforeTool(ctx context.Context, call llm.ToolCall) (blocked ToolResult, run bool, args *string, err error) {
	if a.hooks.BeforeToolCall == nil {
		return ToolResult{}, true, nil, nil
	}
	res, err := a.hooks.BeforeToolCall(ctx, BeforeToolCallInput{
		CallID: call.ID,
		Name:   call.Function.Name,
		Args:   call.Function.Arguments,
	})
	if err != nil {
		return ToolResult{}, false, nil, fmt.Errorf("BeforeToolCall(%s): %w", call.Function.Name, err)
	}
	if !res.Block {
		return ToolResult{}, true, res.Args, nil
	}
	reason := res.Reason
	if reason == "" {
		reason = fmt.Sprintf("tool %q blocked", call.Function.Name)
	}
	return ToolResult{Content: reason, IsError: true}, false, nil, nil
}

// runTool executes call's tool, goroutine-safe; panics become error results.
func (a *Agent) runTool(ctx context.Context, call llm.ToolCall) (result ToolResult) {
	name := call.Function.Name
	tool, ok := a.tools[name]
	if !ok {
		return toolError(fmt.Errorf("unknown tool %q", name))
	}
	defer func() {
		if r := recover(); r != nil {
			result = toolError(recovered("tool "+name, r))
		}
	}()
	return tool.Execute(ctx, call)
}

// afterTool runs AfterToolCall on result and applies its overrides.
func (a *Agent) afterTool(ctx context.Context, call llm.ToolCall, result ToolResult) (_ ToolResult, _ bool, err error) {
	if a.hooks.AfterToolCall == nil {
		return result, false, nil
	}
	// A hook panic fails its call like a hook error.
	defer func() {
		if r := recover(); r != nil {
			err = recovered("AfterToolCall("+call.Function.Name+")", r)
		}
	}()
	res, err := a.hooks.AfterToolCall(ctx, AfterToolCallInput{
		CallID: call.ID,
		Name:   call.Function.Name,
		Args:   call.Function.Arguments,
		Result: result,
	})
	if err != nil {
		return ToolResult{}, false, fmt.Errorf("AfterToolCall(%s): %w", call.Function.Name, err)
	}
	if res.Content != nil {
		result.Content = *res.Content
	}
	if res.IsError != nil {
		result.IsError = *res.IsError
	}
	if res.Media != nil {
		result.Media = res.Media
	}
	return result, res.Terminate, nil
}

// transformContext runs a copy of the transcript through TransformContext.
func (a *Agent) transformContext(ctx context.Context) ([]llm.Message, error) {
	a.mu.Lock()
	msgs := slices.Clone(a.messages)
	a.mu.Unlock()

	if a.hooks.TransformContext == nil {
		return msgs, nil
	}
	out, err := a.hooks.TransformContext(ctx, msgs)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return msgs, nil
	}
	return out, nil
}

// callSteering invokes the SteeringMessages hook and returns its messages.
func (a *Agent) callSteering(ctx context.Context) ([]llm.Message, error) {
	if a.hooks.SteeringMessages == nil {
		return nil, nil
	}
	return a.hooks.SteeringMessages(ctx)
}

// callFollowUp invokes the FollowUpMessages hook and returns its messages.
func (a *Agent) callFollowUp(ctx context.Context) ([]llm.Message, error) {
	if a.hooks.FollowUpMessages == nil {
		return nil, nil
	}
	return a.hooks.FollowUpMessages(ctx)
}

// callBeforePark returns BeforePark's [event.AgentParked]; zero value when unset.
func (a *Agent) callBeforePark(ctx context.Context) (event.AgentParked, error) {
	if a.hooks.BeforePark == nil {
		return event.AgentParked{}, nil
	}
	return a.hooks.BeforePark(ctx)
}

// awaitReply blocks until a reply arrives or ctx ends.
func (a *Agent) awaitReply(ctx context.Context) (llm.Message, bool) {
	a.mu.Lock()
	ch := a.inputCh
	a.mu.Unlock()
	if ch == nil {
		return llm.Message{}, false
	}
	select {
	case input := <-ch:
		return input, true
	case <-ctx.Done():
		return llm.Message{}, false
	}
}

// cleanupRun resets the run state, then sends [event.AgentEnd].
func (a *Agent) cleanupRun(ctx context.Context, end event.AgentEnd, result chan<- runResult) {
	a.settle()

	a.mu.Lock()
	// Messages are cloned in the reset's critical section.
	end.Messages = slices.Clone(a.messages)
	// What failed the run, or who aborted it.
	end.Err = a.lastErr
	if end.Reason == event.EndAborted {
		end.Err = context.Cause(ctx)
	}
	// Releases the run ctx before the agent reads idle.
	a.cancel(nil)
	doneCh := a.doneCh
	a.running = false
	a.streaming = false
	a.cancel = nil
	a.inputCh = nil
	a.pendingToolCalls = nil
	a.mu.Unlock()

	a.send(ctx, end)
	if result != nil {
		result <- runResult{end: end, err: end.Err}
	}
	close(doneCh)
}

// appendMessage appends one message to the transcript under [Agent.mu].
func (a *Agent) appendMessage(msg llm.Message) {
	a.mu.Lock()
	a.messages = append(a.messages, msg)
	a.mu.Unlock()
}

// appendMessages appends messages to the transcript, locking once.
func (a *Agent) appendMessages(msgs []llm.Message) {
	if len(msgs) == 0 {
		return
	}
	a.mu.Lock()
	a.messages = append(a.messages, msgs...)
	a.mu.Unlock()
}

// setStreaming flips the streaming flag visible through [Agent.State].
func (a *Agent) setStreaming(on bool) {
	a.mu.Lock()
	a.streaming = on
	a.mu.Unlock()
}

// setPendingToolCalls replaces the pending tool call IDs [Agent.State] reports.
func (a *Agent) setPendingToolCalls(calls []llm.ToolCall) {
	pending := make(map[string]bool, len(calls))
	for _, c := range calls {
		pending[c.ID] = true
	}
	a.mu.Lock()
	a.pendingToolCalls = pending
	a.mu.Unlock()
}

// clearPendingToolCalls drops the tool-call ID map after the batch.
func (a *Agent) clearPendingToolCalls() {
	a.mu.Lock()
	a.pendingToolCalls = nil
	a.mu.Unlock()
}

// emitError records err and emits an [event.Error].
func (a *Agent) emitError(ctx context.Context, err error) {
	a.mu.Lock()
	a.lastErr = err
	a.mu.Unlock()
	a.send(ctx, event.Error{Err: err.Error()})
}

// emitTurnUsage emits the provider-reported usage as [event.TurnUsage].
func (a *Agent) emitTurnUsage(ctx context.Context, usage *llm.Usage, toolCalls, turn int) {
	tu := event.TurnUsage{Turn: turn, ToolCalls: toolCalls}
	if usage != nil {
		tu.PromptTokens = usage.PromptTokens
		tu.CompletionTokens = usage.CompletionTokens
		tu.CachedTokens = usage.CachedTokens
	}
	a.send(ctx, tu)
}

// endGrace bounds a closed agent's wait to deliver AgentEnd.
const endGrace = 5 * time.Second

// send delivers ev; control events wait for the consumer.
func (a *Agent) send(ctx context.Context, ev event.Event) {
	if a.events == nil {
		return
	}
	switch ev.(type) {
	case event.MessageUpdate, event.ThinkingUpdate, event.TurnUsage:
		a.offer(ev)
	case event.AgentEnd:
		// AgentEnd waits for its consumer; [Agent.Close] bounds the wait.
		select {
		case a.events <- ev:
		case <-a.closing:
			// A consumer that is still draining gets its end event.
			timer := time.NewTimer(endGrace)
			defer timer.Stop()
			select {
			case a.events <- ev:
			case <-timer.C:
				slog.Error("agent: AgentEnd not delivered, consumer is gone")
			}
		}
	default:
		select {
		case a.events <- ev:
		case <-ctx.Done():
			a.offer(ev)
		}
	}
}

// offer delivers ev only when the channel has room.
func (a *Agent) offer(ev event.Event) {
	select {
	case a.events <- ev:
	default:
		slog.Warn("agent: dropping event, channel full", "type", fmt.Sprintf("%T", ev))
	}
}
