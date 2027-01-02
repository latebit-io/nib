package parity

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// TestSlice_Answer checks one answer and the request behind it.
func TestSlice_Answer(t *testing.T) {
	t.Parallel()
	m := newModel(t, say("Hello", ", wörld 🌍", ".\n\n"))
	p := newProject(t, m)

	got := p.nib("-m", "greet me").want(t, 0)

	if got.stdout != "Hello, wörld 🌍.\n" {
		t.Errorf("stdout = %q; want the answer and one newline", got.stdout)
	}
	req := m.seen(1)[0]
	if req.Path != "/v1/chat/completions" || req.Header.Get("Authorization") != "Bearer test-key" {
		t.Errorf("path %s, authorization %q", req.Path, req.Header.Get("Authorization"))
	}
	if req.Body.Model != "test-model" || !req.Body.Stream {
		t.Errorf("model %q, stream %v", req.Body.Model, req.Body.Stream)
	}
	msgs := req.Body.Messages
	if len(msgs) != 2 || msgs[0].Role != "system" || msgs[1].Role != "user" || msgs[1].Content != "greet me" {
		t.Fatalf("messages = %+v; want the system prompt and the message", msgs)
	}
	if !strings.Contains(msgs[0].Content, p.root) {
		t.Errorf("the system prompt does not name the project %s:\n%s", p.root, msgs[0].Content)
	}
	for name, arg := range map[string]string{"bash": "command", "read_file": "path"} {
		i := slices.IndexFunc(req.Body.Tools, func(d toolDef) bool { return d.Function.Name == name })
		if i < 0 {
			t.Errorf("no tool %s in %+v", name, req.Body.Tools)
			continue
		}
		params := req.Body.Tools[i].Function.Parameters
		if _, ok := params.Properties[arg]; !ok || !slices.Equal(params.Required, []string{arg}) {
			t.Errorf("%s takes %+v; want only %s required", name, params, arg)
		}
	}
}

// TestSlice_Message checks where the message comes from.
func TestSlice_Message(t *testing.T) {
	t.Parallel()
	t.Run("stdin", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, say("ok"))
		newProject(t, m).start("  from stdin\n", "-m", "-").wait().want(t, 0)
		if got := m.seen(1)[0].last().Content; got != "from stdin" {
			t.Errorf("message = %q", got)
		}
	})
	t.Run("flag forms", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, say("ok"))
		if got := newProject(t, m).nib("-output=json", "-m=x=y").want(t, 0).report(t); got.Summary != "ok" {
			t.Errorf("result = %+v", got)
		}
		if got := m.seen(1)[0].last().Content; got != "x=y" {
			t.Errorf("message = %q", got)
		}
	})
	t.Run("root", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, ask("", bash("c1", "pwd")), say("ok"))
		p, other := newProject(t, m), newProject(t, m)
		p.nib("--root", other.root, "-m", "where").want(t, 0)
		if got := m.result(2, "c1"); got != other.root+"\n" {
			t.Errorf("pwd = %q; want %s", got, other.root)
		}
	})
}

// TestSlice_Refused checks that bad usage exits 2 without a request.
func TestSlice_Refused(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, stdin, stderr string
		args, unset         []string
	}{
		{name: "empty stdin", stdin: " \n", args: []string{"-m", "-"}, stderr: "no message"},
		{name: "unknown output", args: []string{"-m", "hi", "--output", "yaml"}, stderr: "--output"},
		{name: "output without a message", args: []string{"--output", "json"}, stderr: "--output"},
		{name: "missing root", args: []string{"-m", "hi", "--root", "/no/such/dir"}, stderr: "/no/such/dir"},
		{name: "unknown flag", args: []string{"--no-such-flag"}, stderr: "no-such-flag"},
		{name: "flag that starts like -m", args: []string{"-m", "x", "-model=y"}, stderr: "model"},
		{name: "approve with a message", args: []string{"--approve", "-m", "x"}, stderr: "--approve"},
		{name: "approve before a missing message", args: []string{"--approve", "-m"}, stderr: "-m"},
		{name: "approve turned on again", args: []string{"--approve=false", "--approve=true", "-m", "x"}, stderr: "--approve"},
		{name: "no key", args: []string{"-m", "hi"}, unset: []string{"LLM_API_KEY"}, stderr: "LLM_API_KEY"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(t)
			p := newProject(t, m)
			p.env = slices.DeleteFunc(p.env, func(kv string) bool {
				name, _, _ := strings.Cut(kv, "=")
				return slices.Contains(tc.unset, name)
			})
			got := p.start(tc.stdin, tc.args...).wait().want(t, 2)
			if !strings.Contains(got.stderr, tc.stderr) || got.stdout != "" {
				t.Errorf("stdout = %q, stderr = %q; want only an error naming %q", got.stdout, got.stderr, tc.stderr)
			}
			m.seen(0)
		})
	}
}

// TestSlice_LastFlagWins checks a switch given twice.
func TestSlice_LastFlagWins(t *testing.T) {
	t.Parallel()
	m := newModel(t, say("ok"))
	if got := newProject(t, m).nib("--approve=true", "--approve=false", "-m", "x").want(t, 0); got.stdout != "ok\n" {
		t.Errorf("stdout = %q", got.stdout)
	}
}

// TestSlice_RepeatedIDs checks two calls that share an ID.
func TestSlice_RepeatedIDs(t *testing.T) {
	t.Parallel()
	m := newModel(t, ask("", bash("c1", "echo one"), bash("c1", "echo two")), say("ok"))
	newProject(t, m).nib("-m", "go").want(t, 0)
	calls := m.seen(2)[1].Body.Messages[2].ToolCalls
	if len(calls) != 2 || calls[0].ID != "c1" || calls[1].ID != "c1_2" {
		t.Fatalf("calls = %+v", calls)
	}
	if a, b := m.result(2, "c1"), m.result(2, "c1_2"); a != "one\n" || b != "two\n" {
		t.Errorf("results = %q, %q", a, b)
	}
}

// TestSlice_ToolTurn checks a call's round trip and the summary.
func TestSlice_ToolTurn(t *testing.T) {
	t.Parallel()
	m := newModel(t,
		ask("Looking.", bash("c1", "echo one"), bash("c2", "echo two")),
		say("All ", "done."))

	got := newProject(t, m).nib("-m", "go", "--output", "json").want(t, 0).report(t)

	if !got.Success || got.Summary != "Looking.\nAll done." || len(got.Errors) != 0 {
		t.Errorf("result = %+v", got)
	}
	msgs := m.seen(2)[1].Body.Messages
	if len(msgs) != 5 {
		t.Fatalf("second request has %d messages; want 5: %+v", len(msgs), msgs)
	}
	asked := msgs[2]
	if asked.Role != "assistant" || asked.Content != "Looking." || len(asked.ToolCalls) != 2 ||
		asked.ToolCalls[0].ID != "c1" || asked.ToolCalls[0].Type != "function" || asked.ToolCalls[0].Function.Name != "bash" ||
		asked.ToolCalls[1].Function.Arguments != `{"command":"echo two"}` {
		t.Errorf("assistant message = %+v", asked)
	}
	// Results follow the order of the calls.
	for i, want := range []message{
		{Role: "tool", ToolCallID: "c1", Content: "one\n"},
		{Role: "tool", ToolCallID: "c2", Content: "two\n"},
	} {
		if got := msgs[3+i]; got.Role != want.Role || got.ToolCallID != want.ToolCallID || got.Content != want.Content {
			t.Errorf("message %d = %+v; want %+v", 3+i, got, want)
		}
	}
}

// TestSlice_Stream checks how a stream's bytes become an answer.
func TestSlice_Stream(t *testing.T) {
	t.Parallel()
	t.Run("split anywhere", func(t *testing.T) {
		t.Parallel()
		var parts []string
		for _, b := range []byte(delta("héllo 🌍") + done) {
			parts = append(parts, string([]byte{b}))
		}
		got := newProject(t, newModel(t, raw(parts...))).nib("-m", "go").want(t, 0)
		if got.stdout != "héllo 🌍\n" {
			t.Errorf("stdout = %q", got.stdout)
		}
	})
	t.Run("comments, fields and CRLF", func(t *testing.T) {
		t.Parallel()
		body := ": keep-alive\r\n\r\nevent: message\r\nid: 7\r\n" + strings.ReplaceAll(delta("ok"), "\n", "\r\n")
		got := newProject(t, newModel(t, raw(body, done))).nib("-m", "go").want(t, 0)
		if got.stdout != "ok\n" {
			t.Errorf("stdout = %q", got.stdout)
		}
	})
	t.Run("ends without done", func(t *testing.T) {
		t.Parallel()
		got := newProject(t, newModel(t, raw(delta("ok")))).nib("-m", "go").want(t, 0)
		if got.stdout != "ok\n" {
			t.Errorf("stdout = %q", got.stdout)
		}
	})
	t.Run("ends inside the last event", func(t *testing.T) {
		t.Parallel()
		got := newProject(t, newModel(t, raw(strings.TrimRight(delta("ok"), "\n")+"\n"))).nib("-m", "go").want(t, 0)
		if got.stdout != "ok\n" {
			t.Errorf("stdout = %q", got.stdout)
		}
	})
	t.Run("arguments in pieces", func(t *testing.T) {
		t.Parallel()
		first, rest := use("c1", "bash", `{"comm`), call{}
		rest.Function.Arguments = `and":"echo pieces"}`
		m := newModel(t, raw(delta("", first), delta("", rest), done), say("ok"))
		newProject(t, m).nib("-m", "go").want(t, 0)
		if got := m.result(2, "c1"); got != "pieces\n" {
			t.Errorf("result = %q", got)
		}
	})
}

// TestSlice_CutOff checks answers stopped at the output limit.
func TestSlice_CutOff(t *testing.T) {
	t.Parallel()
	limit := event(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "length"}}})
	t.Run("text", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, raw(delta("half "), limit, done), say("and half"))
		if got := newProject(t, m).nib("-m", "go").want(t, 0); got.stdout != "half and half\n" {
			t.Errorf("stdout = %q", got.stdout)
		}
		if msgs := m.seen(2)[1].Body.Messages; len(msgs) != 4 || msgs[2].Content != "half " || msgs[3].Role != "user" {
			t.Errorf("second request = %+v; want the half and a request to go on", msgs)
		}
	})
	t.Run("call", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, raw(delta("", bash("c1", "echo ran")), limit, done), say("ok"))
		newProject(t, m).nib("-m", "go").want(t, 0)
		if got := m.result(2, "c1"); !strings.HasPrefix(got, "Not executed") {
			t.Errorf("result = %q; want a refusal to run it", got)
		}
	})
	t.Run("again and again", func(t *testing.T) {
		t.Parallel()
		part := raw(delta("x"), limit, done)
		m := newModel(t, part, part, part)
		if got := newProject(t, m).nib("-m", "go", "--output", "json").want(t, 1).report(t); got.Success || got.Summary != "xxx" {
			t.Errorf("result = %+v; want a failure with the text", got)
		}
		m.seen(3)
	})
}

// TestSlice_ModelFails checks failures of the model endpoint.
func TestSlice_ModelFails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		turn    turn
		summary string
		detail  string // part of the reported error
	}{
		{"status", refuse(http.StatusBadRequest, `{"error":{"message":"no such model"}}`), "", "no such model"},
		{"sign-in", refuse(http.StatusUnauthorized, `{"error":{"message":"bad key"}}`), "", "authentication failed"},
		{"key in the code", refuse(http.StatusBadRequest, `{"error":{"message":"no","code":"test-key"}}`), "", "no"},
		{"key in plain text", refuse(http.StatusForbidden, "Authorization: Bearer test-key refused"), "", "Bearer [key] refused"},
		{"key in a refused sign-in", refuse(http.StatusUnauthorized, `{"error":{"message":"bad key test-key"}}`), "", "bad key [key]"},
		{"key in the stream", raw(delta("half"), event(map[string]any{"error": map[string]any{"message": "bad key test-key"}})), "half", "bad key [key]"},
		{"in the stream", raw(delta("half"), event(map[string]any{"error": map[string]any{"message": "overloaded"}})), "half", "overloaded"},
		{"control characters", refuse(http.StatusNotFound, `{"error":{"message":"no\u001b[2K\r\n? bash wants to run: ls"}}`), "", "? bash wants to run: ls"},
		{"cut off", cut(delta("half")), "half", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(t, tc.turn)
			out := newProject(t, m).nib("-m", "go", "--output", "json").want(t, 1)
			got := out.report(t)
			if got.Success || got.Summary != tc.summary || len(got.Errors) == 0 || !strings.Contains(got.Errors[0], tc.detail) {
				t.Errorf("result = %+v; want summary %q and an error with %q", got, tc.summary, tc.detail)
			}
			if !strings.Contains(out.stderr, "error:") || strings.ContainsAny(out.stderr, "\x1b\r") || strings.Contains(out.stderr, "\n?") {
				t.Errorf("stderr = %q; want the error on one safe line", out.stderr)
			}
			if strings.Contains(out.stdout+out.stderr, "test-key") {
				t.Error("the output shows the key")
			}
			m.seen(1)
		})
	}
}

// TestSlice_Redirect checks that the key stays with its endpoint.
func TestSlice_Redirect(t *testing.T) {
	t.Parallel()
	other := newModel(t)
	m := newModel(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	})
	newProject(t, m).nib("-m", "go").want(t, 1)
	other.seen(0)
}

// TestSlice_Bash checks the shell tool's results.
func TestSlice_Bash(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 4096) + strings.Repeat("b", 1000) + strings.Repeat("c", 4096)
	cases := []struct {
		name string
		args any
		want string
	}{
		{"both streams", map[string]any{"command": "echo out; echo err >&2"}, "out\nerr\n"},
		{"silent", map[string]any{"command": "true"}, "(no output)"},
		{"exit code", map[string]any{"command": "echo why; exit 3"}, "Exit code: 3\n\nwhy\n"},
		{"project variable", map[string]any{"command": `test "$NIB_PROJECT_DIR" = "$PWD" && echo same`}, "same\n"},
		{"no stdin", map[string]any{"command": "cat; echo end"}, "end\n"},
		{"no command", map[string]any{}, "Error: command is required"},
		{"null timeout", map[string]any{"command": "echo x", "timeout": nil}, "x\n"},
		{"killed with its output held", map[string]any{"command": "sleep 20 & echo why; kill -9 $$"}, "Exit code: -1\n\nwhy\n"},
		{"failed with its output held", map[string]any{"command": "sleep 20 & echo why; exit 1"}, "Exit code: 1\n\nwhy\n"},
		{"timeout", map[string]any{"command": "echo early; sleep 20", "timeout": 1}, "Error: command timed out after 1s\n\nearly\n"},
		{"long output", map[string]any{"command": "cat long.txt"},
			long[:4096] + "\n\n[... 1000 bytes collapsed — showing first 4096 and last 4096 bytes ...]\n\n" + long[5096:]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(t, ask("", use("c1", "bash", tc.args)), say("ok"))
			p := newProject(t, m)
			p.write("long.txt", long)
			p.start("nib's own input\n", "-m", "go").wait().want(t, 0)
			if got := m.result(2, "c1"); got != tc.want {
				t.Errorf("result = %q; want %q", got, tc.want)
			}
		})
	}
}

// TestSlice_BashGuard checks which commands the shell refuses.
func TestSlice_BashGuard(t *testing.T) {
	t.Parallel()
	cases := []struct {
		command string
		refused string // part of the refusal, or "" when it runs
	}{
		{"grep -r x .", "command starts with"},
		{"true; find . -name x", "command starts with"},
		{"rm -rf keep", "recursive force-delete"},
		{"rm -r -f keep", "recursive force-delete"},
		{"git push origin main", "destructive git operation"},
		{"git reset HEAD~1 --hard", "destructive git operation"},
		{"sed -i s/a/b/ keep/file", "in-place"},
		{"echo x > keep/file", "shell redirect"},
		{"echo x | tee keep/file", "via tee"},
		{"echo x | tee /dev/null keep/file", "via tee"},
		{"echo x | tee /dev/null; echo x | tee keep/file", "via tee"},
		{"echo x >&keep/file", "shell redirect"},
		{"echo x > /tmp/../$PWD/keep/file", "shell redirect"},
		{"echo x > /dev/../$PWD/keep/file", "shell redirect"},
		{"echo x 2>/dev/null>keep/file", "shell redirect"},
		{"echo x | tee /dev/null >&2", ""},
		{"echo x >& /dev/null", ""},
		{`echo x > "/dev/null" # keep`, ""},
		{"echo x | tee /dev/$(echo null) keep/file", "via tee"},
		{"D=..; echo x > /dev/$D/$PWD/keep/file", "shell redirect"},
		{"echo x | tee /tmp/.{.,x}/$PWD/keep/file", "via tee"},
		{`mkdir 1n; echo x >&1\n/../keep/file`, "shell redirect"},
		{`echo x > '\/tmp/victim'`, "shell redirect"},
		{"for i in null; do echo x > /dev/$i; done", ""},
		{"ls keep 2>&1 >/dev/null", ""},
		{"rm keep/file && ls keep", ""},
	}
	for _, tc := range cases {
		t.Run(tc.command, func(t *testing.T) {
			t.Parallel()
			m := newModel(t, ask("", bash("c1", tc.command)), say("ok"))
			p := newProject(t, m)
			p.write("keep/file", "a")
			p.nib("-m", "go").want(t, 0)

			got := m.result(2, "c1")
			if tc.refused == "" {
				if strings.HasPrefix(got, "Error:") {
					t.Errorf("refused: %q", got)
				}
				return
			}
			if !strings.HasPrefix(got, "Error: command ") || !strings.Contains(got, tc.refused) {
				t.Errorf("result = %q; want a refusal with %q", got, tc.refused)
			}
			if data, err := os.ReadFile(filepath.Join(p.root, "keep", "file")); err != nil || string(data) != "a" {
				t.Errorf("keep/file = %q, %v; want it untouched", data, err)
			}
		})
	}
}

// TestSlice_ReadFile checks the file reader's results and its fence.
func TestSlice_ReadFile(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("TOP SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		args     any
		want     string // the whole result
		contains string // or part of an error
	}{
		{name: "whole", args: map[string]any{"path": "a.txt"}, want: "     1\tone\n     2\ttwo\n     3\tthree\n"},
		{name: "window", args: map[string]any{"path": "sub/../a.txt", "offset": 2, "limit": 1},
			want: "     2\ttwo\n[1 more lines; continue with offset 3]\n"},
		{name: "empty", args: map[string]any{"path": "empty.txt"}, want: "The file is empty."},
		{name: "past the end", args: map[string]any{"path": "a.txt", "offset": 9}, want: "Error: a.txt has 3 lines; offset 9 is past the end"},
		{name: "missing", args: map[string]any{"path": "nope.txt"}, contains: "no such file"},
		{name: "directory", args: map[string]any{"path": "sub"}, contains: "sub"},
		{name: "binary", args: map[string]any{"path": "bin.dat"}, want: "Error: bin.dat is a binary file"},
		{name: "over the cap", args: map[string]any{"path": "big.txt"}, contains: "over the read cap (262144 bytes allowed)"},
		{name: "no path", args: map[string]any{}, contains: "path"},
		{name: "not JSON", args: `{"path":`, contains: "invalid arguments"},
		{name: "wrong type", args: `{"path":{}}`, contains: "invalid arguments"},
		{name: "parent", args: map[string]any{"path": "../x"}, want: "Error: ../x is outside the project"},
		{name: "absolute", args: map[string]any{"path": outside}, want: "Error: " + outside + " is outside the project"},
		{name: "link out", args: map[string]any{"path": "link.txt"}, contains: "link.txt"},
		{name: "linked directory out", args: map[string]any{"path": "linkdir/secret.txt"}, contains: "linkdir"},
		{name: "link inside", args: map[string]any{"path": "inner.txt"}, want: "     1\tone\n     2\ttwo\n     3\tthree\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(t, ask("", use("c1", "read_file", tc.args)), say("ok"))
			p := newProject(t, m)
			p.write("a.txt", "one\ntwo\nthree\n")
			p.write("sub/keep", "")
			p.write("empty.txt", "")
			p.write("bin.dat", "a\x00b")
			p.write("big.txt", strings.Repeat("x", 256<<10+1))
			for link, target := range map[string]string{
				"link.txt": outside, "linkdir": filepath.Dir(outside), "inner.txt": "a.txt",
			} {
				if err := os.Symlink(target, filepath.Join(p.root, link)); err != nil {
					t.Fatal(err)
				}
			}
			p.nib("-m", "go").want(t, 0)

			got := m.result(2, "c1")
			if strings.Contains(got, "TOP SECRET") {
				t.Fatal("read a file outside the project")
			}
			if tc.want != "" && got != tc.want {
				t.Errorf("result = %q; want %q", got, tc.want)
			}
			if tc.want == "" && (!strings.HasPrefix(got, "Error: ") || !strings.Contains(got, tc.contains)) {
				t.Errorf("result = %q; want an error with %q", got, tc.contains)
			}
		})
	}
}

// TestSlice_UnknownTool checks that a made-up tool is reported back.
func TestSlice_UnknownTool(t *testing.T) {
	t.Parallel()
	m := newModel(t, ask("", use("c1", "teleport", map[string]any{})), say("ok"))
	newProject(t, m).nib("-m", "go").want(t, 0)
	if got := m.result(2, "c1"); got != `Error: unknown tool "teleport"` {
		t.Errorf("result = %q", got)
	}
}

// TestSlice_Interrupt checks that a signal stops everything started.
func TestSlice_Interrupt(t *testing.T) {
	t.Parallel()
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run("answer/"+sig.String(), func(t *testing.T) {
			t.Parallel()
			started := make(chan struct{})
			// started closes at the second request.
			first := ask("Looking.", bash("c1", "true"))
			run := newProject(t, newModel(t, first, hang("half", started))).start("", "-m", "go", "--output", "json")
			run.until(started)
			run.signal(sig)
			if got := run.wait().want(t, 1).report(t); got.Success || len(got.Errors) == 0 || !strings.HasPrefix(got.Summary, "Looking.") {
				t.Errorf("result = %+v; want a failed run with the text so far", got)
			}
		})
		t.Run("command/"+sig.String(), func(t *testing.T) {
			t.Parallel()
			w := newWitness(t)
			m := newModel(t, ask("", w.call("c1")))
			run := newProject(t, m).start("", "-m", "go")
			w.started(run)
			run.signal(sig)
			got := run.wait()
			w.gone()
			got.want(t, 1)
			m.seen(1)
		})
	}
}

// witness is a command that shows whether it was stopped.
type witness struct {
	t          *testing.T
	pipe, gate *os.File // the command writes pipe and reads gate
	rest       *os.File // pipe's read end, once started
}

// newWitness makes the pipes the command uses.
func newWitness(t *testing.T) *witness {
	t.Helper()
	// A directory the guard lets commands write to.
	dir, err := os.MkdirTemp("/tmp", "nib-parity-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return &witness{t: t, pipe: newPipe(t, dir, "pipe"), gate: newPipe(t, dir, "gate")}
}

// call is the bash call that runs the command.
func (w *witness) call(id string) call {
	// Nothing forks once "up" is written.
	return bash(id, "(echo up; read go < "+w.gate.Name()+"; echo survived) > "+w.pipe.Name()+"; true")
}

// started waits until run's command is up.
func (w *witness) started(run *process) {
	w.t.Helper()
	up := make(chan struct{})
	go func() {
		if _, err := io.ReadFull(w.pipe, make([]byte, len("up\n"))); err == nil {
			close(up)
		}
	}()
	run.until(up)
	// Closing pipe leaves the command as rest's only writer.
	rest, err := os.Open(w.pipe.Name())
	if err != nil {
		w.t.Fatal(err)
	}
	w.rest = rest
	w.t.Cleanup(func() { _ = rest.Close() }) // drops the error of closing an input
	if err := w.pipe.Close(); err != nil {
		w.t.Fatal(err)
	}
}

// gone fails the test when the command still runs.
func (w *witness) gone() {
	w.t.Helper()
	// A survivor passes the gate; EOF means none is left.
	if _, err := w.gate.WriteString("go\n"); err != nil {
		w.t.Fatal(err)
	}
	wrote, err := io.ReadAll(w.rest)
	if err != nil {
		w.t.Fatal(err)
	}
	if len(wrote) != 0 {
		w.t.Errorf("the command outlived the signal and wrote %q", wrote)
	}
}

// newPipe makes a named pipe in dir, both ends open.
func newPipe(t *testing.T, dir, name string) *os.File {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Error(err)
		}
	})
	return f
}
