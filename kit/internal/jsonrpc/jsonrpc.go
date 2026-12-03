// Package jsonrpc is a JSON-RPC 2.0 connection over a pair of streams,
// with requests going both ways: what the LSP client and the ACP server
// share. The framing is the caller's choice.
package jsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"sync"
	"time"
)

const (
	// outboxSize is how many messages may wait to be written.
	outboxSize = 256
	// MaxMessageSize bounds one message either way unless [Options] says
	// otherwise: the other side's framing is not trusted with memory.
	MaxMessageSize = 10 << 20
)

// ErrClosed is a call on a connection that has ended.
var ErrClosed = errors.New("connection closed")

// JSON-RPC's own error codes.
const (
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternal       = -32603
)

// Error is an error response, either way. A handler that returns one
// answers with it as it is; any other error answers [CodeInternal].
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error implements error.
func (e *Error) Error() string { return fmt.Sprintf("error %d: %s", e.Code, e.Message) }

// message is any JSON-RPC message; which fields are set says which kind.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"` // a number or a string; ours are numbers
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// reply is a response's result or error.
type reply struct {
	result json.RawMessage
	err    error
}

// Options says how a connection frames and names itself.
type Options struct {
	// Name prefixes errors and logs: "lsp", "acp".
	Name string
	// Framing delimits messages: [Headers] or [Lines].
	Framing Framing
	// Block makes a send wait for room in a full write queue. Without
	// it the send fails, so a caller holding a lock is never held up.
	Block bool
	// MaxMessageSize, when above zero, replaces the package's bound on
	// one message, for a protocol that carries images.
	MaxMessageSize int
}

// Conn is one connection. Writes are queued; a reader routes responses
// to their callers and the other side's notifications and requests to
// handlers.
type Conn struct {
	opts   Options
	r      *bufio.Reader
	closer io.Closer // the read side, closed to stop the reader
	w      io.WriteCloser

	outbox   chan []byte
	done     chan struct{}  // the reader has stopped
	closed   chan struct{}  // Close was called: a send stops waiting for room
	cutoff   chan struct{}  // nothing more is queued: the writer flushes and stops
	flushed  chan struct{}  // the writer has stopped
	handlers sync.WaitGroup // requests being answered
	once     sync.Once
	// admit is held for reading by a send. Close takes it to set stopped,
	// so no message is queued behind the writer's last look.
	admit   sync.RWMutex
	stopped bool
	// ctx ends with the connection: a handler still working can stop.
	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	closing  bool // Close has begun
	next     int
	pending  map[int]chan reply
	notify   map[string]func(json.RawMessage)
	requests map[string]Handler
}

// Handler answers one request. Its ctx ends with the connection.
type Handler func(ctx context.Context, params json.RawMessage) (any, error)

// After is a handler's result with something to do once the response
// is queued: what the handler sends from Then reaches the other side
// after its answer.
type After struct {
	Result any
	Then   func()
}

// New returns a connection that reads r and writes w once [Conn.Start]
// is called; Close closes both. Set the handlers in between, so the
// other side's first message finds them.
func New(r io.ReadCloser, w io.WriteCloser, opts Options) *Conn {
	ctx, cancel := context.WithCancel(context.Background())
	return &Conn{
		opts:     opts,
		r:        bufio.NewReaderSize(r, 64<<10),
		closer:   r,
		w:        w,
		outbox:   make(chan []byte, outboxSize),
		done:     make(chan struct{}),
		closed:   make(chan struct{}),
		cutoff:   make(chan struct{}),
		flushed:  make(chan struct{}),
		ctx:      ctx,
		cancel:   cancel,
		pending:  map[int]chan reply{},
		notify:   map[string]func(json.RawMessage){},
		requests: map[string]Handler{},
	}
}

// Start begins reading and writing. Call it once, before Close.
func (c *Conn) Start() {
	go c.read()
	go c.write()
}

// Stalled returns a connection whose other side never reads: up to room
// messages queue, then a send fails; take removes the oldest. It is for
// tests of what sits on a connection, and is not to be closed.
func Stalled(opts Options, room int) (c *Conn, take func()) {
	c = &Conn{opts: opts, outbox: make(chan []byte, room), closed: make(chan struct{}), done: make(chan struct{}), pending: map[int]chan reply{}}
	return c, func() { <-c.outbox }
}

// Done is closed once the reader has stopped: the other side is gone,
// or Close was called.
func (c *Conn) Done() <-chan struct{} { return c.done }

// OnNotification handles the other side's notifications for method.
// They run on the reader, in the order they came: a slow one holds up
// everything behind it.
func (c *Conn) OnNotification(method string, handle func(json.RawMessage)) {
	c.mu.Lock()
	c.notify[method] = handle
	c.mu.Unlock()
}

// OnRequest answers the other side's requests for method, each on its
// own goroutine. A method with no handler gets "method not found".
func (c *Conn) OnRequest(method string, handle Handler) {
	c.mu.Lock()
	c.requests[method] = handle
	c.mu.Unlock()
}

// Call sends a request and waits for its response, ctx or the end. ctx
// also bounds the wait for room in a full write queue.
func (c *Conn) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p, err := c.begin(ctx, method, params)
	if err != nil {
		return nil, err
	}
	return p.Wait(ctx)
}

// Pending is a request sent, its response not yet waited for.
type Pending struct {
	c  *Conn
	id int
	ch chan reply
}

// Begin queues a request: what is queued after it reaches the other
// side after it. With Block it waits for room; [Conn.Call] bounds that.
func (c *Conn) Begin(method string, params any) (Pending, error) {
	return c.begin(context.Background(), method, params)
}

func (c *Conn) begin(ctx context.Context, method string, params any) (Pending, error) {
	raw, err := c.encodeParams(params)
	if err != nil {
		return Pending{}, err
	}
	c.mu.Lock()
	id := c.next
	c.next++
	ch := make(chan reply, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	if err := c.send(ctx, message{JSONRPC: "2.0", ID: json.RawMessage(strconv.Itoa(id)), Method: method, Params: raw}, false); err != nil {
		c.forget(id)
		return Pending{}, err
	}
	return Pending{c: c, id: id, ch: ch}, nil
}

// Wait waits for the response to a call Begin queued, ctx or the end.
func (p Pending) Wait(ctx context.Context) (json.RawMessage, error) {
	c, id, ch := p.c, p.id, p.ch
	select {
	case r, ok := <-ch:
		if !ok {
			return nil, c.errClosed()
		}
		return r.result, r.err
	case <-ctx.Done():
		c.forget(id)
		return nil, ctx.Err()
	case <-c.done:
		// An answer that came just before the end is still the answer.
		select {
		case r, ok := <-ch:
			if ok {
				return r.result, r.err
			}
		default:
		}
		c.forget(id)
		return nil, c.errClosed()
	}
}

// Notify sends a notification.
func (c *Conn) Notify(method string, params any) error {
	raw, err := c.encodeParams(params)
	if err != nil {
		return err
	}
	return c.send(context.Background(), message{JSONRPC: "2.0", Method: method, Params: raw}, false)
}

// closeGrace bounds how long Close waits for handlers to answer, and
// again for what is queued to be written.
const closeGrace = time.Second

// Close ends the connection. Handlers are told to stop and given a
// moment to answer, and what is queued is written: a side that hangs up
// after its last request still gets the answer. The write side closes first.
func (c *Conn) Close() {
	c.once.Do(func() {
		c.cancel()
		c.mu.Lock()
		c.closing = true // no handler starts from here on
		c.mu.Unlock()
		wait(c.handlers.Wait)
		close(c.closed)
		c.admit.Lock()
		c.stopped = true
		c.admit.Unlock()
		close(c.cutoff)
		wait(func() { <-c.flushed })
		if err := c.w.Close(); err != nil {
			slog.Debug(c.opts.Name+": closing the write side", "err", err)
		}
		if err := c.closer.Close(); err != nil {
			slog.Debug(c.opts.Name+": closing the read side", "err", err)
		}
	})
	<-c.done
}

// wait runs until, for no longer than [closeGrace].
func wait(until func()) {
	done := make(chan struct{})
	go func() {
		until()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(closeGrace):
	}
}

// errClosed is [ErrClosed] under the connection's name.
func (c *Conn) errClosed() error { return fmt.Errorf("%s: %w", c.opts.Name, ErrClosed) }

// encodeParams marshals params, or nothing for nil: JSON-RPC wants
// absent params left out, not null.
func (c *Conn) encodeParams(params any) (json.RawMessage, error) {
	if params == nil {
		return nil, nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("%s: encode params: %w", c.opts.Name, err)
	}
	return raw, nil
}

// maxSize is the bound on one message.
func (c *Conn) maxSize() int {
	if c.opts.MaxMessageSize > 0 {
		return c.opts.MaxMessageSize
	}
	return MaxMessageSize
}

// errTooLarge is a message over [MaxMessageSize].
var errTooLarge = errors.New("message over the size cap")

// send queues one message, framed. A reply still goes out after the
// reader has stopped: the other side may have closed only its output.
// Anything else is refused then, as nothing can answer or act on it.
func (c *Conn) send(ctx context.Context, m message, reply bool) error {
	body, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("%s: encode: %w", c.opts.Name, err)
	}
	if len(body) > c.maxSize() {
		return fmt.Errorf("%s: %w: %d bytes, the cap is %d", c.opts.Name, errTooLarge, len(body), c.maxSize())
	}
	framed := c.opts.Framing.frame(body)
	// A call whose context has ended sends nothing; a reply still goes.
	if err := ctx.Err(); err != nil && !reply {
		return err
	}
	c.admit.RLock()
	defer c.admit.RUnlock()
	if c.stopped {
		return c.errClosed()
	}
	gone := c.done
	if reply {
		gone = nil // never ready
	}
	select {
	case <-gone:
		return c.errClosed()
	default:
	}
	if !c.opts.Block {
		select {
		case c.outbox <- framed:
			return nil
		default:
			return fmt.Errorf("%s: write queue full", c.opts.Name)
		}
	}
	select {
	case c.outbox <- framed:
		return nil
	case <-c.closed:
		return c.errClosed()
	case <-gone:
		return c.errClosed()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Conn) write() {
	// Closed before Close is called from here: it waits for this.
	defer close(c.flushed)
	for {
		select {
		case m := <-c.outbox:
			if _, err := c.w.Write(m); err != nil {
				select {
				case <-c.closed: // expected while closing
				default:
					slog.Debug(c.opts.Name+": write", "err", err)
					// A side that takes no input cannot answer: end it all,
					// so no call waits for a reply that will not come.
					go c.Close()
				}
				return
			}
		case <-c.cutoff:
			c.flush()
			return
		}
	}
}

// flush writes what was queued before the connection closed.
func (c *Conn) flush() {
	for {
		select {
		case m := <-c.outbox:
			if _, err := c.w.Write(m); err != nil {
				return
			}
		default:
			return
		}
	}
}

func (c *Conn) read() {
	defer close(c.done)
	defer c.cancel()
	defer c.drain()
	for {
		body, err := c.opts.Framing.read(c.r, c.maxSize())
		if err != nil {
			select {
			case <-c.closed: // expected while closing
			default:
				if !errors.Is(err, io.EOF) {
					slog.Debug(c.opts.Name+": read", "err", err)
				}
			}
			return
		}
		var m message
		if err := json.Unmarshal(body, &m); err != nil {
			slog.Debug(c.opts.Name+": a message that is not JSON", "err", err)
			continue
		}
		switch {
		case m.Method != "" && m.ID != nil:
			c.mu.Lock()
			if !c.closing {
				c.handlers.Add(1)
				go c.answer(m.ID, m.Method, m.Params) // a handler must not hold up the reader
			}
			c.mu.Unlock()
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

// deliver hands a response to its caller.
func (c *Conn) deliver(m message) {
	id, err := strconv.Atoi(string(m.ID))
	if err != nil { // not one of ours (a null id, say): no call of ours is dropped for it
		slog.Debug(c.opts.Name+": a response nobody waits for", "id", string(m.ID))
		return
	}
	c.mu.Lock()
	ch, ok := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if !ok {
		slog.Debug(c.opts.Name+": a response nobody waits for", "id", string(m.ID))
		return
	}
	switch {
	case m.Error != nil:
		ch <- reply{err: fmt.Errorf("%s: %w", c.opts.Name, m.Error)}
	case m.Result == nil: // left out, which a null result is not
		ch <- reply{err: fmt.Errorf("%s: a response with neither a result nor an error", c.opts.Name)}
	default:
		ch <- reply{result: m.Result}
	}
}

// answer replies to one request, with its id as it came.
func (c *Conn) answer(id json.RawMessage, method string, params json.RawMessage) {
	defer c.handlers.Done()
	c.mu.Lock()
	handle := c.requests[method]
	c.mu.Unlock()
	out := message{JSONRPC: "2.0", ID: id}
	var then func()
	if handle == nil {
		out.Error = &Error{Code: CodeMethodNotFound, Message: "method not supported: " + method}
	} else {
		result, err := handle(c.ctx, params)
		if after, ok := result.(After); ok {
			result, then = after.Result, after.Then
		}
		if err == nil {
			out.Result, err = json.Marshal(result)
		}
		if err != nil {
			out.Error, then = asError(err), nil
		}
	}
	// Not c.ctx: an answer is still sent while the connection closes.
	err := c.send(context.Background(), out, true)
	if errors.Is(err, errTooLarge) {
		// The other side still waits under this id: it is told why.
		out.Result, out.Error, then = nil, &Error{Code: CodeInternal, Message: "the result is over the message size cap"}, nil
		err = c.send(context.Background(), out, true)
	}
	if err != nil {
		slog.Debug(c.opts.Name+": answering", "method", method, "err", err)
		return
	}
	if then != nil {
		then()
	}
}

// asError is the response a handler's error becomes.
func asError(err error) *Error {
	if e, ok := errors.AsType[*Error](err); ok {
		return e
	}
	return &Error{Code: CodeInternal, Message: err.Error()}
}

// forget drops a call nobody waits for any more.
func (c *Conn) forget(id int) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// drain ends every waiting call: the other side is gone.
func (c *Conn) drain() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
}
