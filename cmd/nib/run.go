package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/event"
	"github.com/latebit-io/nib/kit/headless"
	"github.com/latebit-io/nib/kit/memory"
)

// eventBufferSize is the kit events channel capacity. Generous enough
// that high-volume token streams from a chatty model never wedge the
// translator on a slow consumer.
const eventBufferSize = 128

// indexWriteTimeout bounds the index-update RPC so a stuck demarkus
// store cannot wedge nib shutdown.
const indexWriteTimeout = 5 * time.Second

// runAgent runs the agent once on message and prints the result: its
// final summary, or with asJSON the whole result. The binary writes the
// index entry itself, so it holds when the agent runs out of budget.
func runAgent(ctx context.Context, root string, store memory.Store, message string, chosen choices, asJSON bool) error {
	resolved, provider, err := newProvider(root)
	if err != nil {
		return err
	}
	chosen.providerFor = providerFor(func() *llmconfig.Resolved { return resolved })

	sessionID := newSessionID(time.Now(), message)
	slog.Debug("session", "id", sessionID)
	chosen.session = sessionID

	assembly, err := assemble(ctx, root, buildSystemPrompt(sessionID), store, chosen)
	if err != nil {
		return setupErr("%v", err)
	}
	defer closeAssembly(assembly)
	defer assembly.Hooks.SessionEnd(context.WithoutCancel(ctx), "other")
	assembly.StartSession(ctx, "startup")
	prompt, err := assembly.Hooks.Prompt(ctx, message)
	if err != nil {
		// A blocked prompt is a failed run: JSON output gets a result too.
		if asJSON {
			blocked := &headless.Result{Errors: []string{err.Error()}}
			if perr := printResult(os.Stdout, blocked, true); perr != nil {
				return errors.Join(err, perr)
			}
		}
		return err
	}
	ag, err := assembly.Agent(provider)
	if err != nil {
		return setupErr("agent: %v", err)
	}

	sub, err := ag.Subscribe(kit.SubscribeOptions{BufferSize: eventBufferSize})
	if err != nil {
		return setupErr("subscribe: %v", err)
	}
	events := sub.Events()

	// A single run ends where the agent would wait for a reply.
	runner := headless.New(ag, events)
	result := runner.Run(ctx, prompt)
	if again := assembly.Hooks.Stop(ctx, result.Summary, false); again != "" {
		// A single run has no conversation to go on in.
		slog.Info("a Stop hook asked the agent to go on; a single run does not", "reason", again)
	}

	// Close drains the translator and any trailing AgentEnd → AgentDone
	// the foundation emits in response to the Runner's Cancel; without a
	// concurrent drain, the translator would block on the still-buffered
	// subscription inbox.
	closeAgent(ag, events)

	status := classifyStatus(ctx, result)

	recordSession(store, sessionID, message, status)

	if err := printResult(os.Stdout, result, asJSON); err != nil {
		return err
	}
	if status != statusSuccess {
		if len(result.Errors) > 0 {
			return fmt.Errorf("agent completed with errors: %s", result.Errors[0])
		}
		return fmt.Errorf("agent completed with errors")
	}
	return nil
}

// maxMessageSize bounds a message read from stdin.
const maxMessageSize = 10 << 20

// messageFrom returns the run's message; "-" reads it from in, so a
// script can pipe a long one.
func messageFrom(message string, in io.Reader) (string, error) {
	if message != "-" {
		return message, nil
	}
	data, err := io.ReadAll(io.LimitReader(in, maxMessageSize+1))
	if err != nil {
		return "", setupErr("read stdin: %v", err)
	}
	if len(data) > maxMessageSize {
		return "", setupErr("the message on stdin is over %d bytes", maxMessageSize)
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "", setupErr("no message on stdin")
	}
	return text, nil
}

// printResult writes a single run's result: its summary as text, or
// the whole result as JSON, which a failed run prints too.
func printResult(w io.Writer, result *headless.Result, asJSON bool) error {
	var err error
	switch {
	case asJSON:
		err = result.WriteJSON(w)
	case result.Summary != "":
		// One newline ends it, however the answer ended.
		_, err = fmt.Fprintln(w, strings.TrimRight(result.Summary, "\n"))
	}
	if err != nil {
		return fmt.Errorf("write result: %w", err)
	}
	return nil
}

// recordSession adds the session to the index. A failure does not
// change the run's outcome, but is said aloud: --list would otherwise
// be silently out of date.
func recordSession(store memory.Store, sessionID, message string, status sessionStatus) {
	// A fresh context: the run's may already be cancelled.
	ctx, cancel := context.WithTimeout(context.Background(), indexWriteTimeout)
	defer cancel()
	if err := writeIndexEntry(ctx, store, sessionID, message, status); err != nil {
		warn("update "+indexPath, err)
	}
}

// closeAgent shuts down the agent and drains any trailing events so the
// kit translator goroutine can exit cleanly. Close emits a final
// AgentDone (Success=false because Close calls Cancel internally);
// without a consumer it would wedge the translator on a blocking
// control-event send.
func closeAgent(ag *kit.Agent, events <-chan event.Event) {
	drainDone := make(chan struct{})
	go func() {
		for {
			select {
			case <-drainDone:
				return
			case <-events:
			}
		}
	}()
	ag.Close()
	close(drainDone)
}

// classifyStatus derives the index entry's status marker from the
// runner result. The Runner exits cleanly on [event.AgentWaiting]
// (single-shot mode) with Success=true; ctx cancellation surfaces as
// Success=false plus a non-nil ctx.Err on the parent context.
func classifyStatus(ctx context.Context, r *headless.Result) sessionStatus {
	if r.Success {
		return statusSuccess
	}
	if ctx.Err() != nil {
		return statusCancelled
	}
	return statusFailed
}
