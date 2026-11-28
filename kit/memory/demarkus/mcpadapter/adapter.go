// Package mcpadapter implements memory.Store by calling the demarkus-mcp
// MCP server over stdio through a single long-lived MCP client; the
// server process itself is managed by kit/memory/demarkus/server.
package mcpadapter

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/latebit-io/nib/kit/internal/termsafe"
	"github.com/latebit-io/nib/kit/mcp"
	"github.com/latebit-io/nib/kit/memory"
)

// caller is the narrow surface of mcp.Client used by the adapter. Defined
// locally so tests can substitute a stub without spinning up a subprocess.
type caller interface {
	CallToolResult(ctx context.Context, name string, args map[string]any) (mcp.ToolResult, error)
}

// Adapter implements memory.Store by invoking MCP tools on a demarkus-mcp server.
type Adapter struct {
	client caller
}

// New returns an Adapter backed by the given MCP client. The client must
// already be initialized (Initialize called) and connected to a demarkus-mcp
// server started with -host pointing at the project's demarkus-server.
func New(client *mcp.Client) *Adapter {
	return &Adapter{client: client}
}

// Fetch retrieves a document by path. It asks for the whole body: newer
// servers otherwise answer a large document with an outline and a repeat
// fetch with a notice, and a caller would publish either back as the body.
func (a *Adapter) Fetch(ctx context.Context, p string) (memory.Document, error) {
	r, err := a.client.CallToolResult(ctx, "mark_fetch", map[string]any{"url": p, "force": true})
	if err != nil {
		return memory.Document{}, fmt.Errorf("memory: mark_fetch: %w", err)
	}
	rp, err := readReply(p, r)
	if err != nil {
		return memory.Document{}, err
	}
	return rp.document(p, true)
}

// docFence is the line newer servers open a document's body with, to
// mark it as data; the same name closes it.
var docFence = regexp.MustCompile(`^<(doc-[0-9a-f]+)>\n`)

// unfence returns the document inside a server's <doc-…> fence, or body
// itself when it has none (an older server).
func unfence(body string) string {
	m := docFence.FindStringSubmatch(body)
	if m == nil {
		return body
	}
	// The closing fence is a line of its own; the same text inside a line
	// is the document's, and cutting there would lose the rest.
	closing := "\n</" + m[1] + ">"
	end := strings.LastIndex(body, closing)
	if end < 0 {
		return body
	}
	if rest := body[end+len(closing):]; rest != "" && rest[0] != '\n' {
		return body
	}
	return body[len(m[0]) : end+1]
}

// Publish creates or updates a document with optimistic concurrency.
func (a *Adapter) Publish(ctx context.Context, p, body string, expectedVersion int) (memory.Document, error) {
	args := map[string]any{
		"url":              p,
		"body":             body,
		"expected_version": expectedVersion,
	}
	r, err := a.client.CallToolResult(ctx, "mark_publish", args)
	if err != nil {
		return memory.Document{}, fmt.Errorf("memory: mark_publish: %w", err)
	}
	rp, err := readReply(p, r)
	if err != nil {
		return memory.Document{}, err
	}
	return rp.document(p, false)
}

// Append adds content to the end of an existing document.
func (a *Adapter) Append(ctx context.Context, p, body string, expectedVersion int) (memory.Document, error) {
	args := map[string]any{
		"url":              p,
		"body":             body,
		"expected_version": expectedVersion,
	}
	r, err := a.client.CallToolResult(ctx, "mark_append", args)
	if err != nil {
		return memory.Document{}, fmt.Errorf("memory: mark_append: %w", err)
	}
	rp, err := readReply(p, r)
	if err != nil {
		return memory.Document{}, err
	}
	return rp.document(p, false)
}

// List returns the document paths under a directory.
func (a *Adapter) List(ctx context.Context, dir string) ([]string, error) {
	r, err := a.client.CallToolResult(ctx, "mark_list", map[string]any{"url": dir})
	if err != nil {
		return nil, fmt.Errorf("memory: mark_list: %w", err)
	}
	rp, err := readReply(dir, r)
	if err != nil {
		return nil, err
	}
	return extractLinks(dir, rp.body), nil
}

// maxReason caps the server's explanation carried in an error.
const maxReason = 500

// reply is a successful server answer: its headers, and its body out of
// any fence.
type reply struct {
	headers map[string]string
	body    string
}

// readReply checks a tool result and splits it. Every call reads its
// answer here, so a format change is handled once and a refusal always
// carries the server's reason (a near-duplicate names the document to use).
func readReply(p string, r mcp.ToolResult) (reply, error) {
	if r.IsError {
		return reply{}, fmt.Errorf("%w: %s", memory.ErrServer, termsafe.Line(r.Text, maxReason))
	}
	headers, body, err := parseResult(r.Text)
	if err != nil {
		return reply{}, err
	}
	body = unfence(body)
	if err := statusError(p, headers); err != nil {
		if errors.Is(err, memory.ErrServer) {
			if reason := termsafe.Line(body, maxReason); reason != "" {
				err = fmt.Errorf("%w: %s", err, reason)
			}
		}
		return reply{}, err
	}
	return reply{headers: headers, body: body}, nil
}

// document is the reply as the document at p. A write answers with an
// acknowledgement, not the text, so withBody is false for one.
func (rp reply) document(p string, withBody bool) (memory.Document, error) {
	version, err := parseVersion(rp.headers["version"])
	if err != nil {
		return memory.Document{}, fmt.Errorf("memory: malformed response: %w", err)
	}
	doc := memory.Document{Path: p, Version: version, Modified: rp.headers["modified"]}
	if withBody {
		doc.Body = rp.body
	}
	return doc, nil
}

// statusError maps the status word to a [memory] sentinel: only ok,
// created and appended succeed, so a failure body is never data. Newer
// servers follow the word with more ("created v3 (was v2)").
func statusError(p string, meta map[string]string) error {
	status, _, _ := strings.Cut(meta["status"], " ")
	switch status {
	case "ok", "created", "appended":
		return nil
	case "not-found":
		return fmt.Errorf("%w: %s", memory.ErrNotFound, p)
	case "conflict", "merge-candidate":
		// "merge-candidate" (demarkus-server 0.17.x) means the server could
		// 3-way merge, but it is still a version mismatch under the
		// [memory.Store] contract, so both surface as ErrConflict.
		return fmt.Errorf("%w: %s (server-status=%s server-version=%s)", memory.ErrConflict, p, meta["status"], meta["server-version"])
	case "unauthorized":
		return fmt.Errorf("%w: %s", memory.ErrAuth, p)
	case "archived":
		// Archived documents return their last version; without this the
		// caller could not tell them from live documents.
		return fmt.Errorf("%w: %s is archived", memory.ErrNotFound, p)
	case "":
		return fmt.Errorf("%w: missing status line in response", memory.ErrServer)
	default:
		return fmt.Errorf("%w: status=%s", memory.ErrServer, meta["status"])
	}
}

// parseResult splits a demarkus-mcp response into "key: value" header
// lines and the body after the first blank line; a response with no
// blank line (an error with headers only) has an empty body.
func parseResult(text string) (headers map[string]string, body string, err error) {
	headers = make(map[string]string)
	idx := 0
	for idx < len(text) {
		nl := strings.IndexByte(text[idx:], '\n')
		var line string
		if nl < 0 {
			line = text[idx:]
			idx = len(text)
		} else {
			line = text[idx : idx+nl]
			idx += nl + 1
		}
		if line == "" {
			// Blank separator: remainder is the body.
			body = text[idx:]
			return headers, body, nil
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			return nil, "", fmt.Errorf("%w: malformed header line %q", memory.ErrServer, line)
		}
		headers[strings.TrimSpace(key)] = strings.TrimSpace(val)
	}
	// No blank separator — headers only, no body.
	return headers, "", nil
}

// parseVersion converts a header version string to int. An empty value
// yields zero, matching demarkus behavior when the server omits the field
// (e.g. LIST responses).
func parseVersion(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("parse version %q: %w", s, err)
	}
	return n, nil
}

// extractLinks pulls `- [text](target)` link targets from a LIST response body,
// resolving relative targets against the requested directory so callers get
// absolute paths usable with Fetch. Trailing slashes on directory entries are
// preserved (path.Join would strip them).
func extractLinks(dir, body string) []string {
	var paths []string
	for line := range strings.Lines(body) {
		start := strings.Index(line, "](")
		if start < 0 {
			continue
		}
		rest := line[start+2:]
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			continue
		}
		target := rest[:end]
		if target == "" {
			continue
		}
		if !strings.HasPrefix(target, "/") {
			base := dir
			if !strings.HasSuffix(base, "/") {
				base += "/"
			}
			target = base + target
		}
		paths = append(paths, target)
	}
	return paths
}
