package pluginhooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/latebit-io/nib/kit"
)

const (
	// maxLoggedValue bounds one argument kept in the transcript.
	maxLoggedValue = 4 << 10
	// staleAfter is how long an unwritten transcript is kept.
	staleAfter = 7 * 24 * time.Hour
)

// loggedKeys are the arguments a transcript keeps.
var loggedKeys = []string{"file_path", "path", "notebook_path", "command", "url", "route", "subagent_type"}

// SetTranscript logs the tool calls that ran to path.
func (d *Dispatcher) SetTranscript(path string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.wanted = path
	d.mu.Unlock()
	// No log is kept without a plugin's hooks.
	if len(d.hooked()) == 0 || d.transcript() != "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		slog.Warn("pluginhooks: no transcript for the hooks", "err", err)
		return
	}
	sweep(filepath.Dir(path))
	if err := appendFile(path, nil); err != nil {
		slog.Warn("pluginhooks: no transcript for the hooks", "err", err)
		return
	}
	d.mu.Lock()
	d.log = path
	d.mu.Unlock()
}

// transcript returns the log's path, or "" without one.
func (d *Dispatcher) transcript() string {
	if d == nil {
		return ""
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.log
}

// entry is one transcript line, a one-block message.
type entry struct {
	Type    string `json:"type"`
	Message struct {
		Content []block `json:"content"`
	} `json:"message"`
}

// block is a tool_use call or its tool_result outcome.
type block struct {
	Type      string          `json:"type"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

// record appends a call that ran and its outcome.
func (d *Dispatcher) record(c kit.AfterToolCallInput) {
	path := d.transcript()
	if path == "" {
		return
	}
	var lines bytes.Buffer
	enc := json.NewEncoder(&lines)
	use, result := entry{Type: "assistant"}, entry{Type: "user"}
	use.Message.Content = []block{{Type: "tool_use", ID: c.CallID, Name: ccName(c.Name), Input: bounded(ccInput(c.Name, c.Args))}}
	result.Message.Content = []block{{Type: "tool_result", ToolUseID: c.CallID, IsError: c.Result.IsError}}
	for _, e := range []entry{use, result} {
		if err := enc.Encode(e); err != nil {
			slog.Warn("pluginhooks: transcript line", "err", err)
			return
		}
	}
	// Both lines go in one write.
	if err := appendFile(path, lines.Bytes()); err != nil {
		slog.Warn("pluginhooks: write transcript", "path", path, "err", err)
	}
}

// sweep removes dir's transcripts unwritten for [staleAfter].
func sweep(dir string) {
	logs, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		slog.Warn("pluginhooks: sweep transcripts", "err", err)
		return
	}
	for _, log := range logs {
		info, err := os.Stat(log)
		if err != nil || time.Since(info.ModTime()) < staleAfter {
			continue // gone already, or still someone's
		}
		if err := os.Remove(log); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("pluginhooks: remove stale transcript", "path", log, "err", err)
		}
	}
}

// Close releases the dispatcher's transcript.
func (d *Dispatcher) Close() { d.dropTranscript() }

// dropTranscript removes the log once the session's hooks have ended.
func (d *Dispatcher) dropTranscript() {
	if path := d.transcript(); path != "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("pluginhooks: remove transcript", "path", path, "err", err)
		}
	}
}

// appendFile appends data to an owner-only file, creating it.
func appendFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// bounded keeps arguments' [loggedKeys], each cut to [maxLoggedValue].
func bounded(args json.RawMessage) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(args, &obj) != nil {
		return json.RawMessage("null")
	}
	kept := map[string]json.RawMessage{}
	for _, key := range loggedKeys {
		value, ok := obj[key]
		var text string
		switch {
		case !ok:
		case len(value) <= maxLoggedValue:
			kept[key] = value
		case json.Unmarshal(value, &text) == nil:
			kept[key] = quoted(head(text, maxLoggedValue))
		}
	}
	data, err := json.Marshal(kept)
	if err != nil {
		return json.RawMessage("null")
	}
	return data
}

// head returns the first limit bytes of text, rune-aligned.
func head(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "")
}
