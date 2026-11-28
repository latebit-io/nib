package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// idle is a session ready to use whose server never reads: what the
// client sends is queued, up to room messages.
func idle(t *testing.T, c *Client, language string, room int) *session {
	t.Helper()
	s := &session{ready: make(chan struct{}), conf: Server{Language: language},
		conn: &conn{outbox: make(chan []byte, room), closed: make(chan struct{})},
		docs: map[string]*document{}, diags: map[string][]diagnostic{}, diagsFor: map[string]int{}, last: map[string]int{}, pub: make(chan struct{})}
	close(s.ready)
	c.running[language] = s
	return s
}

func publish(t *testing.T, s *session, uri string, version int) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"uri": uri, "version": version, "diagnostics": []any{map[string]any{"message": "v" + string(rune('0'+version))}}})
	if err != nil {
		t.Fatal(err)
	}
	s.published(raw)
}

// TestSession_SyncCommitsOnlyWhatWasSent: a change the queue could not
// take leaves the document as the server has it, so a retry sends it.
func TestSession_SyncCommitsOnlyWhatWasSent(t *testing.T) {
	c := New(t.TempDir(), []Server{{Language: "x", Extensions: []string{".x"}}})
	s := idle(t, c, "x", 1)
	path := filepath.Join(c.root, "a.x")
	if err := c.Sync(t.Context(), path, "one"); err != nil {
		t.Fatal(err)
	}
	if err := c.Sync(t.Context(), path, "two"); err == nil {
		t.Fatal("a full queue must fail the change")
	}
	if d := s.docs[fileURI(path)]; d.version != 1 || d.text != "one" {
		t.Errorf("document = %+v; want version 1 as sent", d)
	}
	<-s.conn.outbox // the queue drains
	if err := c.Sync(t.Context(), path, "two"); err != nil || s.docs[fileURI(path)].version != 2 {
		t.Errorf("retry: %v, %+v; want version 2 sent", err, s.docs[fileURI(path)])
	}
}

// TestSession_StaleDiagnosticsDropped: diagnostics for an older version
// do not replace the newer ones.
func TestSession_StaleDiagnosticsDropped(t *testing.T) {
	c := New(t.TempDir(), []Server{{Language: "x", Extensions: []string{".x"}}})
	s := idle(t, c, "x", 10)
	path := filepath.Join(c.root, "a.x")
	for _, text := range []string{"one", "two"} {
		if err := c.Sync(t.Context(), path, text); err != nil {
			t.Fatal(err)
		}
	}
	uri := fileURI(path)
	publish(t, s, uri, 2)
	publish(t, s, uri, 1)
	if got := s.diags[uri]; len(got) != 1 || got[0].Message != "v2" || s.diagsFor[uri] != 2 {
		t.Errorf("diagnostics = %+v for %d; want version 2's", got, s.diagsFor[uri])
	}
}

// TestDiagnostics_Superseded: a wait whose text another caller replaced
// returns nothing, unsettled, not the newer text's diagnostics.
func TestDiagnostics_Superseded(t *testing.T) {
	c := New(t.TempDir(), []Server{{Language: "x", Extensions: []string{".x"}}})
	s := idle(t, c, "x", 10)
	path := filepath.Join(c.root, "a.x")
	type result struct {
		diags   []Diagnostic
		settled bool
	}
	done := make(chan result, 1)
	go func() {
		d, settled, err := c.Diagnostics(t.Context(), path, "one", 5*time.Second)
		if err != nil {
			t.Error(err)
		}
		done <- result{d, settled}
	}()
	for {
		s.mu.Lock()
		opened := s.docs[fileURI(path)] != nil
		s.mu.Unlock()
		if opened {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err := c.Sync(t.Context(), path, "two"); err != nil {
		t.Fatal(err)
	}
	publish(t, s, fileURI(path), 2)
	if r := <-done; r.settled || r.diags != nil {
		t.Errorf("superseded wait = %+v; want nothing, unsettled", r)
	}
}

// TestClient_Drop: a gone file is closed on its server.
func TestClient_Drop(t *testing.T) {
	c := New(t.TempDir(), []Server{{Language: "x", Extensions: []string{".x"}}})
	s := idle(t, c, "x", 10)
	path := filepath.Join(c.root, "a.x")
	if err := c.Sync(t.Context(), path, "one"); err != nil {
		t.Fatal(err)
	}
	if err := c.Drop(path); err != nil || s.docs[fileURI(path)] != nil || len(s.used) != 0 {
		t.Errorf("Drop: %v, docs %v; want it closed", err, s.docs)
	}
	if err := c.Drop(filepath.Join(c.root, "never.x")); err != nil {
		t.Errorf("Drop of a file never opened: %v", err)
	}
}

// TestClient_StartCancelled: a caller whose ctx ends stops waiting for a
// server that does not answer, and Close ends the start.
func TestClient_StartCancelled(t *testing.T) {
	c := New(t.TempDir(), []Server{{Language: "x", Command: "sleep", Args: []string{"30"}, Extensions: []string{".x"}}})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := c.Sync(ctx, filepath.Join(c.root, "a.x"), "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Sync = %v; want the caller's deadline", err)
	}
	closed := make(chan error, 1)
	go func() { closed <- c.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close waited for a server that never started")
	}
}

// TestSession_VersionsOnlyGrow: a file closed and opened again gets a new
// version, so a wait for the old text cannot take the new one's report.
func TestSession_VersionsOnlyGrow(t *testing.T) {
	c := New(t.TempDir(), []Server{{Language: "x", Extensions: []string{".x"}}})
	s := idle(t, c, "x", 10)
	path := filepath.Join(c.root, "a.x")
	if err := c.Sync(t.Context(), path, "A"); err != nil {
		t.Fatal(err)
	}
	if err := c.Drop(path); err != nil {
		t.Fatal(err)
	}
	if err := c.Sync(t.Context(), path, "B"); err != nil {
		t.Fatal(err)
	}
	if v := s.docs[fileURI(path)].version; v != 2 {
		t.Errorf("version after a reopen = %d; want 2", v)
	}
}

// TestSession_NoOpenPastTheLimit: when room cannot be made, no file is
// opened past maxOpen.
func TestSession_NoOpenPastTheLimit(t *testing.T) {
	c := New(t.TempDir(), []Server{{Language: "x", Extensions: []string{".x"}}})
	s := idle(t, c, "x", maxOpen)
	for i := range maxOpen {
		if err := c.Sync(t.Context(), filepath.Join(c.root, strconv.Itoa(i)+".x"), "x"); err != nil {
			t.Fatal(err)
		}
	}
	s.conn.outbox = make(chan []byte, 1) // room for one notice: the close, not the open after it
	if err := c.Sync(t.Context(), filepath.Join(c.root, "new.x"), "x"); err == nil {
		t.Error("an open with no room made must fail")
	}
	if len(s.docs) > maxOpen {
		t.Errorf("%d documents open; want at most %d", len(s.docs), maxOpen)
	}
}

// TestConn_NullIDKeepsCalls: a response with a null id drops no call.
func TestConn_NullIDKeepsCalls(t *testing.T) {
	c := &conn{pending: map[int]chan reply{0: make(chan reply, 1)}}
	c.deliver(message{ID: json.RawMessage("null")})
	if _, ok := c.pending[0]; !ok {
		t.Error("the call with id 0 was dropped")
	}
}
