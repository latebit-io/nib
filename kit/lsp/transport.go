// Package lsp is a Language Server Protocol client for an agent's tools:
// one server per language, started on first use, documents synced with
// their full text, and positions converted to the server's encoding.
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
)

const (
	// outboxSize is how many messages may wait to be written.
	outboxSize = 256
	// maxMessageSize bounds one message either way: a server's
	// Content-Length is not trusted with memory.
	maxMessageSize = 10 << 20
	// maxHeaderSize bounds the header lines before a body.
	maxHeaderSize = 64 << 10
)

// errClosed is a call on a connection that has ended.
var errClosed = errors.New("lsp: connection closed")

// rpcError is an error response, either way.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Error implements error.
func (e *rpcError) Error() string { return fmt.Sprintf("lsp: error %d: %s", e.Code, e.Message) }

// JSON-RPC's codes for a method nobody handles and a handler that failed.
const (
	methodNotFound = -32601
	internalError  = -32603
)

// message is any JSON-RPC message; which fields are set says which kind.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int            `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// reply is a response's result or error.
type reply struct {
	result json.RawMessage
	err    error
}

// conn is JSON-RPC 2.0 over Content-Length framing, as LSP's base
// protocol has it. Writes are queued; a reader routes responses to their
// callers and the server's notifications and requests to handlers.
type conn struct {
	r      *bufio.Reader
	closer io.Closer // the read side, closed to stop the reader
	w      io.WriteCloser

	outbox chan []byte
	done   chan struct{} // the reader has stopped
	closed chan struct{} // Close was called
	once   sync.Once

	mu       sync.Mutex
	next     int
	pending  map[int]chan reply
	notify   map[string]func(json.RawMessage)
	requests map[string]func(json.RawMessage) (any, error)
}

// newConn starts reading r and writing w; close closes both.
func newConn(r io.ReadCloser, w io.WriteCloser) *conn {
	c := &conn{
		r:        bufio.NewReaderSize(r, 64<<10),
		closer:   r,
		w:        w,
		outbox:   make(chan []byte, outboxSize),
		done:     make(chan struct{}),
		closed:   make(chan struct{}),
		pending:  map[int]chan reply{},
		notify:   map[string]func(json.RawMessage){},
		requests: map[string]func(json.RawMessage) (any, error){},
	}
	go c.read()
	go c.write()
	return c
}

// onNotification handles the server's notifications for method.
func (c *conn) onNotification(method string, handle func(json.RawMessage)) {
	c.mu.Lock()
	c.notify[method] = handle
	c.mu.Unlock()
}

// onRequest answers the server's requests for method. A server waits for
// every answer, so a method with no handler gets "method not found".
func (c *conn) onRequest(method string, handle func(json.RawMessage) (any, error)) {
	c.mu.Lock()
	c.requests[method] = handle
	c.mu.Unlock()
}

// call sends a request and waits for its response, ctx or the end.
func (c *conn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	raw, err := encodeParams(params)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	id := c.next
	c.next++
	ch := make(chan reply, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	if err := c.send(message{JSONRPC: "2.0", ID: &id, Method: method, Params: raw}); err != nil {
		c.forget(id)
		return nil, err
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return nil, errClosed
		}
		return r.result, r.err
	case <-ctx.Done():
		c.forget(id)
		return nil, ctx.Err()
	case <-c.done:
		c.forget(id)
		return nil, errClosed
	}
}

// notifyServer sends a notification.
func (c *conn) notifyServer(method string, params any) error {
	raw, err := encodeParams(params)
	if err != nil {
		return err
	}
	return c.send(message{JSONRPC: "2.0", Method: method, Params: raw})
}

// close ends the conn: the write side first, so the server sees EOF.
func (c *conn) close() {
	c.once.Do(func() {
		close(c.closed)
		if err := c.w.Close(); err != nil {
			slog.Debug("lsp: closing the server's input", "err", err)
		}
		if err := c.closer.Close(); err != nil {
			slog.Debug("lsp: closing the server's output", "err", err)
		}
	})
	<-c.done
}

// encodeParams marshals params, or nothing for nil: JSON-RPC wants
// absent params left out, not null.
func encodeParams(params any) (json.RawMessage, error) {
	if params == nil {
		return nil, nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("lsp: encode params: %w", err)
	}
	return raw, nil
}

// send queues one message, framed.
func (c *conn) send(m message) error {
	body, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("lsp: encode: %w", err)
	}
	if len(body) > maxMessageSize {
		return fmt.Errorf("lsp: a %d-byte message is over the %d-byte cap", len(body), maxMessageSize)
	}
	framed := append([]byte("Content-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"), body...)
	select {
	case c.outbox <- framed:
		return nil
	case <-c.closed:
		return errClosed
	default:
		return errors.New("lsp: write queue full")
	}
}

func (c *conn) write() {
	for {
		select {
		case m := <-c.outbox:
			if _, err := c.w.Write(m); err != nil {
				select {
				case <-c.closed: // expected while closing
				default:
					slog.Debug("lsp: write", "err", err)
				}
				return
			}
		case <-c.closed:
			return
		}
	}
}

func (c *conn) read() {
	defer close(c.done)
	defer c.drain()
	for {
		body, err := c.readMessage()
		if err != nil {
			select {
			case <-c.closed: // expected while closing
			default:
				if !errors.Is(err, io.EOF) {
					slog.Debug("lsp: read", "err", err)
				}
			}
			return
		}
		var m message
		if err := json.Unmarshal(body, &m); err != nil {
			slog.Debug("lsp: a message that is not JSON", "err", err)
			continue
		}
		switch {
		case m.Method != "" && m.ID != nil:
			go c.answer(*m.ID, m.Method, m.Params) // a handler must not hold up the reader
		case m.ID != nil:
			c.deliver(m)
		case m.Method != "":
			c.mu.Lock()
			handle := c.notify[m.Method]
			c.mu.Unlock()
			if handle != nil {
				handle(m.Params)
			}
		}
	}
}

// readMessage reads one framed message.
func (c *conn) readMessage() ([]byte, error) {
	length, header := -1, 0
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if header += len(line); header > maxHeaderSize {
			return nil, fmt.Errorf("headers over %d bytes", maxHeaderSize)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if v, ok := strings.CutPrefix(line, "Content-Length:"); ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return nil, fmt.Errorf("Content-Length %q: %w", v, err)
			}
			length = n
		}
	}
	if length < 0 || length > maxMessageSize {
		return nil, fmt.Errorf("Content-Length %d is missing or over %d", length, maxMessageSize)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(c.r, body); err != nil {
		return nil, fmt.Errorf("body: %w", err)
	}
	return body, nil
}

// deliver hands a response to its caller.
func (c *conn) deliver(m message) {
	c.mu.Lock()
	ch, ok := c.pending[*m.ID]
	delete(c.pending, *m.ID)
	c.mu.Unlock()
	if !ok {
		slog.Debug("lsp: a response nobody waits for", "id", *m.ID)
		return
	}
	if m.Error != nil {
		ch <- reply{err: m.Error}
	} else {
		ch <- reply{result: m.Result}
	}
}

// answer replies to one request from the server.
func (c *conn) answer(id int, method string, params json.RawMessage) {
	c.mu.Lock()
	handle := c.requests[method]
	c.mu.Unlock()
	out := message{JSONRPC: "2.0", ID: &id}
	if handle == nil {
		out.Error = &rpcError{Code: methodNotFound, Message: "method not supported: " + method}
	} else {
		result, err := handle(params)
		if err == nil {
			out.Result, err = json.Marshal(result)
		}
		if err != nil {
			out.Error = &rpcError{Code: internalError, Message: err.Error()}
		}
	}
	if err := c.send(out); err != nil {
		slog.Debug("lsp: answering the server", "method", method, "err", err)
	}
}

// forget drops a call nobody waits for any more.
func (c *conn) forget(id int) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// drain ends every waiting call: the server is gone.
func (c *conn) drain() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
}
