package jsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"
)

// peer is a test connection's other end.
type peer struct {
	t   *testing.T
	f   Framing
	in  *bufio.Reader
	out io.WriteCloser
}

// dial returns an f-framed connection and its peer.
func dial(t *testing.T, f Framing, opts Options) (*Conn, *peer) {
	t.Helper()
	fromPeer, toConn := io.Pipe()
	fromConn, toPeer := io.Pipe()
	opts.Name, opts.Framing = "test", f
	c := New(fromPeer, toPeer, opts)
	c.Start()
	t.Cleanup(c.Close)
	return c, &peer{t: t, f: f, in: bufio.NewReader(fromConn), out: toConn}
}

// say writes one message without waiting for its read.
func (p *peer) say(body string) {
	go func() { _, _ = p.out.Write(p.f.frame([]byte(body))) }() // write result dropped
}

// hear reads the next message.
func (p *peer) hear() message {
	p.t.Helper()
	body, err := p.f.read(p.in, MaxMessageSize)
	if err != nil {
		p.t.Fatal(err)
	}
	var m message
	if err := json.Unmarshal(body, &m); err != nil {
		p.t.Fatalf("%s: %v", body, err)
	}
	return m
}

// TestConn_Answers checks answers, handler error codes and unknown methods.
func TestConn_Answers(t *testing.T) {
	for name, f := range map[string]Framing{"headers": Headers, "lines": Lines} {
		t.Run(name, func(t *testing.T) {
			c, p := dial(t, f, Options{})
			c.OnRequest("ok", func(context.Context, json.RawMessage) (any, error) { return []any{nil}, nil })
			c.OnRequest("refused", func(context.Context, json.RawMessage) (any, error) {
				return nil, &Error{Code: -32002, Message: "no such thing"}
			})
			c.OnRequest("broken", func(context.Context, json.RawMessage) (any, error) { return nil, errors.New("boom") })

			p.say(`{"jsonrpc":"2.0","id":"cfg-1","method":"ok","params":{}}`)
			if m := p.hear(); string(m.ID) != `"cfg-1"` || string(m.Result) != "[null]" {
				t.Errorf("answer = %+v; want id \"cfg-1\" and the result", m)
			}
			for method, code := range map[string]int{"refused": -32002, "broken": CodeInternal, "nope": CodeMethodNotFound} {
				p.say(`{"jsonrpc":"2.0","id":7,"method":"` + method + `"}`)
				if m := p.hear(); m.Error == nil || m.Error.Code != code || string(m.ID) != "7" {
					t.Errorf("%s: answer = %+v; want error %d under id 7", method, m, code)
				}
			}
		})
	}
}

// TestConn_Calls checks call results, notifications and skipped non-JSON lines.
func TestConn_Calls(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, p := dial(t, Lines, Options{Block: true})
	told := make(chan string, 1)
	c.OnNotification("note", func(raw json.RawMessage) { told <- string(raw) })

	go func() {
		first := p.hear()
		p.say("\n\nnot json\n" + `{"jsonrpc":"2.0","method":"note","params":{"n":1}}`)
		p.say(`{"jsonrpc":"2.0","id":` + string(first.ID) + `,"result":{"v":2}}`)
		second := p.hear()
		p.say(`{"jsonrpc":"2.0","id":` + string(second.ID) + `,"error":{"code":-32002,"message":"gone"}}`)
	}()
	raw, err := c.Call(ctx, "get", map[string]int{"a": 1})
	if err != nil || string(raw) != `{"v":2}` {
		t.Fatalf("Call = %s, %v; want the result", raw, err)
	}
	if got := <-told; got != `{"n":1}` {
		t.Errorf("notification params = %s", got)
	}
	_, err = c.Call(ctx, "get", nil)
	if e, ok := errors.AsType[*Error](err); !ok || e.Code != -32002 {
		t.Errorf("Call = %v; want the other side's error -32002", err)
	}
}

// TestConn_EndsOnBadInput checks bad input ends connection, calls and handlers.
func TestConn_EndsOnBadInput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c, p := dial(t, Headers, Options{})
	go func() { _, _ = io.WriteString(p.out, strings.Repeat("x", maxHeaderSize+10)) }() // write result dropped
	if _, err := c.Call(ctx, "anything", nil); !errors.Is(err, ErrClosed) {
		t.Errorf("after an endless header: %v; want the connection closed", err)
	}

	fromPeer, _ := io.Pipe()
	c2 := New(fromPeer, failingWriter{}, Options{Name: "test", Framing: Headers})
	c2.Start()
	defer c2.Close()
	if _, err := c2.Call(ctx, "anything", nil); !errors.Is(err, ErrClosed) {
		t.Errorf("after a failed write: %v; want the connection closed", err)
	}

	c3, p3 := dial(t, Lines, Options{})
	ended := make(chan struct{})
	c3.OnRequest("wait", func(ctx context.Context, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		close(ended)
		return nil, ctx.Err()
	})
	p3.say(`{"jsonrpc":"2.0","id":1,"method":"wait"}`)
	time.AfterFunc(20*time.Millisecond, func() { _ = p3.out.Close() }) // close error dropped; the peer hangs up
	select {
	case <-ended:
	case <-ctx.Done():
		t.Error("the handler's context did not end with the connection")
	}
	<-c3.Done()
}

// TestConn_AnswersBeforeClosing checks a departing peer still gets its answer.
func TestConn_AnswersBeforeClosing(t *testing.T) {
	for _, block := range []bool{false, true} {
		answersAfterHalfClose(t, block)
	}
}

func answersAfterHalfClose(t *testing.T, block bool) {
	t.Helper()
	fromPeer, toConn := io.Pipe()
	fromConn, toPeer := io.Pipe()
	c := New(fromPeer, toPeer, Options{Name: "test", Framing: Lines, Block: block})
	c.OnRequest("slow", func(context.Context, json.RawMessage) (any, error) {
		<-c.Done() // answered only once the reader has stopped
		return "late", nil
	})
	c.Start()
	go func() {
		_, _ = toConn.Write(Lines.frame([]byte(`{"jsonrpc":"2.0","id":1,"method":"slow"}`))) // write result dropped
		_ = toConn.Close()                                                                   // close error dropped
	}()
	got := make(chan string, 1)
	go func() {
		body, err := Lines.read(bufio.NewReader(fromConn), MaxMessageSize)
		if err != nil {
			body = []byte(err.Error())
		}
		got <- string(body)
	}()
	<-c.Done()
	if err := c.Notify("note", nil); !errors.Is(err, ErrClosed) {
		t.Errorf("block=%v: Notify after the reader stopped: %v; want it refused", block, err)
	}
	c.Close()
	if err := c.Notify("note", nil); !errors.Is(err, ErrClosed) {
		t.Errorf("block=%v: Notify after Close: %v; want it refused", block, err)
	}
	select {
	case body := <-got:
		if !strings.Contains(body, `"result":"late"`) {
			t.Errorf("the peer read %s; want the answer", body)
		}
	case <-time.After(5 * time.Second):
		t.Error("the answer never came")
	}
}

// TestLines_Cap checks over-cap lines fail; long ones come whole.
func TestLines_Cap(t *testing.T) {
	long := `{"x":"` + strings.Repeat("a", 200<<10) + `"}`
	body, err := Lines.read(bufio.NewReaderSize(strings.NewReader(long+"\n"), 4<<10), MaxMessageSize)
	if err != nil || string(body) != long {
		t.Errorf("a %d-byte line: %d bytes, %v; want it whole", len(long), len(body), err)
	}
	if body, err := Lines.read(bufio.NewReader(strings.NewReader(strings.Repeat("a", 1024)+"\r\n")), 1024); err != nil || len(body) != 1024 {
		t.Errorf("a line of exactly the cap: %d bytes, %v; want it read", len(body), err)
	}
	// Extra carriage returns count toward the cap.
	if _, err := Lines.read(bufio.NewReader(strings.NewReader("{}"+strings.Repeat("\r", 1024)+"\n")), 1024); err == nil {
		t.Error("a line padded with carriage returns past the cap was read")
	}
	if _, err := Lines.read(bufio.NewReader(strings.NewReader(strings.Repeat("a", MaxMessageSize+1)+"\n")), MaxMessageSize); err == nil {
		t.Error("a line over the cap was read")
	}
}

// TestConn_NullIDKeepsCalls checks a null-id response drops no call.
func TestConn_NullIDKeepsCalls(t *testing.T) {
	c := &Conn{pending: map[int]chan reply{0: make(chan reply, 1)}}
	c.deliver(message{ID: json.RawMessage("null")})
	if _, ok := c.pending[0]; !ok {
		t.Error("the call with id 0 was dropped")
	}
}

// failingWriter is an input that is already closed.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func (failingWriter) Close() error              { return nil }

// TestConn_CallBounds checks ctx bounds a call's wait for room.
func TestConn_CallBounds(t *testing.T) {
	full, _ := Stalled(Options{Name: "test", Framing: Lines, Block: true}, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := full.Call(ctx, "get", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Call on a full queue: %v; want the context's end", err)
	}
	if len(full.pending) != 0 {
		t.Errorf("%d calls still wait", len(full.pending))
	}

	c, _ := Stalled(Options{Name: "test", Framing: Lines}, 64)
	var calls []Pending
	for range 64 {
		p, err := c.Begin("get", nil)
		if err != nil {
			t.Fatal(err)
		}
		calls = append(calls, p)
		c.deliver(message{ID: json.RawMessage(strconv.Itoa(p.id)), Result: json.RawMessage("1")})
	}
	close(c.done)
	for _, p := range calls {
		if raw, err := p.Wait(context.Background()); err != nil || string(raw) != "1" {
			t.Fatalf("Wait = %s, %v; want the answer that came before the end", raw, err)
		}
	}
}

// TestConn_OddResponses checks empty responses, null results and oversized results.
func TestConn_OddResponses(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, p := dial(t, Lines, Options{Block: true})
	c.OnRequest("big", func(context.Context, json.RawMessage) (any, error) {
		return strings.Repeat("x", MaxMessageSize), nil
	})
	go func() {
		first := p.hear()
		p.say(`{"jsonrpc":"2.0","id":` + string(first.ID) + `}`)
		second := p.hear()
		p.say(`{"jsonrpc":"2.0","id":` + string(second.ID) + `,"result":null}`)
	}()
	if raw, err := c.Call(ctx, "get", nil); err == nil {
		t.Errorf("Call = %s; want an error for a response with no result", raw)
	}
	if raw, err := c.Call(ctx, "get", nil); err != nil || string(raw) != "null" {
		t.Errorf("Call = %s, %v; want the null result", raw, err)
	}
	p.say(`{"jsonrpc":"2.0","id":7,"method":"big"}`)
	// Closes the connection after five seconds without an answer.
	defer time.AfterFunc(5*time.Second, c.Close).Stop()
	if m := p.hear(); string(m.ID) != "7" || m.Error == nil || m.Error.Code != CodeInternal {
		t.Errorf("answer to an oversized result = %+v; want an error under id 7", m)
	}
}
