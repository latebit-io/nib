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
)

// eventBufferSize is the kit events channel capacity.
const eventBufferSize = 128

// runAgent runs the agent once and prints the result.
func runAgent(ctx context.Context, root string, message string, chosen choices, asJSON bool) error {
	resolved, provider, err := newProvider(root)
	if err != nil {
		return err
	}
	chosen.providerFor = providerFor(func() *llmconfig.Resolved { return resolved })

	sessionID := newSessionID(time.Now(), message)
	slog.Debug("session", "id", sessionID)
	chosen.session = sessionID
	chosen.transcript = true

	assembly, err := assemble(ctx, root, systemPrompt, chosen)
	if err != nil {
		return setupErr("%v", err)
	}
	defer closeAssembly(assembly)
	defer assembly.EndSession(context.WithoutCancel(ctx), "other")
	assembly.StartSession(ctx, "startup")
	prompt, err := assembly.Hooks.Prompt(ctx, message)
	if err != nil {
		// A blocked prompt prints a failed result as JSON.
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

	// The run ends once the agent awaits a reply.
	runner := headless.New(ag, events)
	result := runner.Run(ctx, prompt)
	if again := assembly.Hooks.Stop(ctx, result.Summary, false); again != "" {
		// A single run has no conversation to go on in.
		slog.Info("a Stop hook asked the agent to go on; a single run does not", "reason", again)
	}

	// The agent is closed and its trailing events drained.
	closeAgent(ag, events)

	if err := printResult(os.Stdout, result, asJSON); err != nil {
		return err
	}
	if !result.Success {
		if len(result.Errors) > 0 {
			return fmt.Errorf("agent completed with errors: %s", result.Errors[0])
		}
		return fmt.Errorf("agent completed with errors")
	}
	return nil
}

// maxMessageSize bounds a message read from stdin.
const maxMessageSize = 10 << 20

// messageFrom returns message; "-" reads it from in.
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

// printResult writes the summary, or with asJSON the result.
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

// closeAgent closes the agent and drains its trailing events.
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
