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
	// staleAfter is how long an unwritten transcript is kept: one left by
	// a session that was killed is removed by a later one.
	staleAfter = 7 * 24 * time.Hour
)

// loggedKeys are the arguments a transcript keeps: what a call ran on.
// Other arguments and every result are left out, so a file's content is
// in the log only where a shell command itself spells it out.
var loggedKeys = []string{"file_path", "path", "notebook_path", "command", "url", "route", "subagent_type"}

// SetTranscript keeps a log of the tool calls that ran at path, in the
// shape of Claude Code's transcript, and names it to every hook. The file
// is made now, for a hook to find; logs long left behind are swept.
func (d *Dispatcher) SetTranscript(path string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.wanted = path
	d.mu.Unlock()
	// No log without a plugin's hooks: nothing would read it.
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

// transcript returns the log's path, or "" when none is kept.
func (d *Dispatcher) transcript() string {
	if d == nil {
		return ""
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.log
}

// entry is one transcript line: a message holding one content block.
type entry struct {
	Type    string `json:"type"`
	Message struct {
		Content []block `json:"content"`
	} `json:"message"`
}

// block is a tool call (tool_use) or whether it failed (tool_result).
type block struct {
	Type      string          `json:"type"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

// record appends a call that ran and its outcome, named as a hook knows
// the tool. A failure costs the hooks their history, not the session.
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
	// One write of both lines: appends from calls side by side stay whole.
	if err := appendFile(path, lines.Bytes()); err != nil {
		slog.Warn("pluginhooks: write transcript", "path", path, "err", err)
	}
}

// sweep removes the transcripts in dir that nothing has written to for
// [staleAfter]. A failure leaves them for the next session.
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

// Close releases what the dispatcher holds: its transcript. Safe on a
// nil dispatcher and more than once.
func (d *Dispatcher) Close() { d.dropTranscript() }

// dropTranscript removes the log once the session's hooks have ended.
func (d *Dispatcher) dropTranscript() {
	if path := d.transcript(); path != "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("pluginhooks: remove transcript", "path", path, "err", err)
		}
	}
}

// appendFile adds data to a file only its owner can read, making it.
func appendFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// bounded keeps the [loggedKeys] of a call's arguments, each cut to
// [maxLoggedValue]. Arguments that are no object become null.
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

// head is the first max bytes of text, cut at a whole character.
func head(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "")
}
