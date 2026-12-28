package repl

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/latebit-io/nib/kit/internal/termsafe"
	"github.com/latebit-io/nib/kit/permission"
)

// interaction is a question shown once, answered in lines.
type interaction interface {
	// show puts the question on screen.
	show(r *REPL)
	// take handles a line and reports whether it answered.
	take(r *REPL, line string) bool
	// cancel answers for a person who cannot or will not.
	cancel()
}

// asked is a question on its way to an answer.
type asked struct {
	interaction
	gone <-chan struct{} // closes when nobody waits for the answer
	seen bool            // it was shown
	last bool            // nothing was printed since it was shown
}

// put hands in to the loop, behind all earlier events.
func (r *REPL) put(ctx context.Context, in interaction) bool {
	if r.conv.Flush(ctx) != nil {
		return false
	}
	select {
	case r.asks <- &asked{interaction: in, gone: ctx.Done()}:
		return true
	case <-r.stopped:
	case <-ctx.Done():
	}
	return false
}

// waiting reports whether somebody waits for asking's answer.
func (r *REPL) waiting() bool {
	if r.asking == nil {
		return false
	}
	select {
	case <-r.asking.gone:
		return false
	default:
		return true
	}
}

// question is one approval request and where its answer goes.
type question struct {
	req    permission.Request
	answer chan permission.Decision // room for one value
}

// Ask asks the person to approve req and waits.
func (r *REPL) Ask(ctx context.Context, req permission.Request) (permission.Decision, error) {
	q := &question{req: req, answer: make(chan permission.Decision, 1)}
	if !r.put(ctx, q) {
		return permission.Deny, ctx.Err()
	}
	select {
	case d := <-q.answer:
		return d, nil
	case <-ctx.Done():
		return permission.Deny, ctx.Err()
	}
}

// A question over either size ends with a summary.
const (
	longLines = 10
	longChars = 400
)

func (q *question) show(r *REPL) {
	wants := termsafe.Line(q.req.Tool, maxArgPreview) + " wants to run: "
	detail := termsafe.Escape(q.req.Detail)
	line := "? " + wants + detail
	if q.req.Reason != "" {
		line += "  (" + termsafe.Text(q.req.Reason) + ")"
	}
	r.block(line)
	for l := range strings.Lines(q.req.Preview) {
		r.println("  " + strings.TrimRight(l, "\n"))
	}
	// A long question ends with what it is about.
	lines := strings.Count(strings.TrimRight(q.req.Detail+"\n"+q.req.Preview, "\n"), "\n") + 1
	chars := utf8.RuneCountInString(q.req.Detail + q.req.Preview)
	if lines > longLines || utf8.RuneCountInString(detail+q.req.Preview) > longChars {
		head := termsafe.Line(detail, maxArgPreview)
		r.println(fmt.Sprintf("  in short: %s%s  (%d line(s), %d characters)", wants, head, lines, chars))
	}
	r.print("  allow? [y]es, [a]lways, [n]o: ")
}

// take accepts a clear answer; anything else asks again.
func (q *question) take(r *REPL, line string) bool {
	switch strings.ToLower(line) {
	case "y", "yes":
		q.answer <- permission.Allow
	case "a", "always":
		q.answer <- permission.AllowAlways
	case "n", "no":
		q.answer <- permission.Deny
	default:
		q.show(r)
		return false
	}
	return true
}

func (q *question) cancel() { q.answer <- permission.Deny }
