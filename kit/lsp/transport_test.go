package lsp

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

// frame is one message as the wire carries it.
func frame(body string) string {
	return "Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
}

// TestConn_AnswersStringIDs: a server's request with a string id gets
// its answer under the same id.
func TestConn_AnswersStringIDs(t *testing.T) {
	fromServer, toClient := io.Pipe()
	fromClient, toServer := io.Pipe()
	c := newConn(fromServer, toServer)
	defer c.close()
	c.onRequest("workspace/configuration", func(json.RawMessage) (any, error) { return []any{nil}, nil })
	go func() {
		_, _ = io.WriteString(toClient, frame(`{"jsonrpc":"2.0","id":"cfg-1","method":"workspace/configuration","params":{"items":[{}]}}`)) // the test reads the answer
	}()
	r := &conn{r: bufio.NewReader(fromClient)}
	body, err := r.readMessage()
	if err != nil {
		t.Fatal(err)
	}
	var m message
	if err := json.Unmarshal(body, &m); err != nil || string(m.ID) != `"cfg-1"` || string(m.Result) != "[null]" {
		t.Errorf("answer = %s, %v; want id \"cfg-1\" and the result", body, err)
	}
}

// TestConn_EndsOnBadInput: a header line with no end, or a server that
// takes no input, ends the connection, so a waiting call returns.
func TestConn_EndsOnBadInput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	fromServer, toClient := io.Pipe()
	_, toServer := io.Pipe()
	c := newConn(fromServer, toServer)
	defer c.close()
	go func() { _, _ = io.WriteString(toClient, strings.Repeat("x", maxHeaderSize+10)) }() // never ends a line
	if _, err := c.call(ctx, "anything", nil); !errors.Is(err, errClosed) {
		t.Errorf("after an endless header: %v; want the connection closed", err)
	}

	fromServer2, _ := io.Pipe()
	c2 := newConn(fromServer2, failingWriter{})
	defer c2.close()
	if _, err := c2.call(ctx, "anything", nil); !errors.Is(err, errClosed) {
		t.Errorf("after a failed write: %v; want the connection closed", err)
	}
}

// failingWriter is a server's input that is already closed.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func (failingWriter) Close() error              { return nil }
