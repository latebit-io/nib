package parity

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// roles lists the messages' roles after the system prompt.
func (r request) roles() string {
	var roles []string
	for _, m := range r.Body.Messages[1:] {
		roles = append(roles, m.Role)
	}
	return strings.Join(roles, " ")
}

// last is the request's last message.
func (r request) last() message {
	return r.Body.Messages[len(r.Body.Messages)-1]
}

// TestSession_Conversation checks that each message continues the last.
func TestSession_Conversation(t *testing.T) {
	t.Parallel()
	m := newModel(t, say("Hello", " there"), say("Again\n"))
	s := newProject(t, m).session()

	if got := s.ask("hi"); got != "Hello there\n" {
		t.Errorf("answer = %q; want it on its own line", got)
	}
	if got := s.ask("   "); got != "" {
		t.Errorf("a blank line printed %q", got)
	}
	if got := s.ask("  tell me more\t"); got != "Again\n" {
		t.Errorf("answer = %q; want one newline", got)
	}
	s.end()

	req := m.seen(2)[1]
	if got := req.roles(); got != "user assistant user" {
		t.Fatalf("roles = %s", got)
	}
	msgs := req.Body.Messages
	if msgs[1].Content != "hi" || msgs[2].Content != "Hello there" || msgs[3].Content != "tell me more" {
		t.Errorf("messages = %+v", msgs[1:])
	}
}

// TestSession_Tools checks what is shown of tool calls.
func TestSession_Tools(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 200)
	m := newModel(t,
		ask("Looking.", bash("c1", "echo hi")),
		ask("", bash("c2", "exit 3"), use("c3", "read_file", map[string]any{"path": "none.txt"})),
		ask("", use("c4", "bash", "{\"command\":\n\"echo "+long+"\"}")),
		say("Done."),
	)
	s := newProject(t, m).session()
	got := s.ask("go")
	s.end()

	want := []string{
		"Looking.", `· bash {"command":"echo hi"}`,
		`· bash {"command":"exit 3"}`, "  ! bash failed",
		`· read_file {"path":"none.txt"}`, "  ! read_file failed",
	}
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) != len(want)+2 || lines[len(want)+1] != "Done." {
		t.Fatalf("output:\n%s", got)
	}
	// Sorts the lines of two calls that ran together.
	slices.Sort(lines[2:6])
	slices.Sort(want[2:6])
	if !slices.Equal(lines[:6], want) {
		t.Errorf("lines = %q; want %q", lines[:6], want)
	}
	if call := lines[6]; !strings.HasPrefix(call, `· bash {"command": "echo xxx`) || !strings.HasSuffix(call, "x…") {
		t.Errorf("long call = %q; want one shortened line", call)
	}
}

// TestSession_Interrupt checks that Ctrl-C stops a run, then leaves.
func TestSession_Interrupt(t *testing.T) {
	t.Parallel()
	t.Run("answer", func(t *testing.T) {
		t.Parallel()
		started := make(chan struct{})
		m := newModel(t, hang("half", started), say("ok"))
		s := newProject(t, m).session()
		s.line("one")
		s.until(started)
		s.expect("half")
		s.signal(syscall.SIGINT)
		if got := s.expect(prompt); got != "\n(stopped)\n" {
			t.Errorf("after Ctrl-C: %q", got)
		}
		if got := s.ask("two"); got != "ok\n" {
			t.Errorf("answer = %q", got)
		}
		s.signal(syscall.SIGINT)
		s.wait().want(t, 0)
		if got := m.seen(2)[1].last().Content; got != "two" {
			t.Errorf("last message = %q", got)
		}
	})
	t.Run("command", func(t *testing.T) {
		t.Parallel()
		w := newWitness(t)
		m := newModel(t, ask("", w.call("c1"), use("c2", "read_file", map[string]any{"path": "a"})), say("ok"))
		s := newProject(t, m).session()
		s.line("one")
		w.started(s.process)
		s.signal(syscall.SIGINT)
		s.expect("(stopped)\n")
		w.gone()
		s.expect(prompt)
		s.ask("two")
		s.end()
		// Every call has an answer, also one that never ran.
		req := m.seen(2)[1]
		if got := req.roles(); got != "user assistant tool tool user" {
			t.Fatalf("roles = %s", got)
		}
		if a, b := req.Body.Messages[3], req.Body.Messages[4]; a.ToolCallID != "c1" || b.ToolCallID != "c2" {
			t.Errorf("results = %+v, %+v", a, b)
		}
	})
	t.Run("nothing said", func(t *testing.T) {
		t.Parallel()
		s := newProject(t, newModel(t)).session()
		s.signal(syscall.SIGINT)
		if got := s.wait().want(t, 0).stdout; strings.TrimRight(got, "\n") != prompt || !strings.HasSuffix(got, "\n") {
			t.Errorf("stdout = %q; want the line ended", got)
		}
	})
}

// TestSession_Signals checks that ending the process stops its command.
func TestSession_Signals(t *testing.T) {
	t.Parallel()
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()
			w := newWitness(t)
			s := newProject(t, newModel(t, ask("", w.call("c1")))).session()
			s.line("go")
			w.started(s.process)
			s.signal(sig)
			s.wait().want(t, 0)
			w.gone()
		})
		t.Run(sig.String()+" at the prompt", func(t *testing.T) {
			t.Parallel()
			s := newProject(t, newModel(t)).session()
			s.signal(sig)
			s.wait().want(t, 0)
		})
	}
}

// gated answers with then once open closes, unless hung up.
func gated(open <-chan struct{}, then turn) turn {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-open:
			then(w, r)
		case <-r.Context().Done():
		}
	}
}

// TestSession_Queued checks a message typed while the agent works.
func TestSession_Queued(t *testing.T) {
	t.Parallel()
	t.Run("sent next", func(t *testing.T) {
		t.Parallel()
		open := make(chan struct{})
		m := newModel(t, gated(open, say("first")), say("second"))
		s := newProject(t, m).session()
		s.line("one")
		s.line("two")
		s.expect("(queued")
		close(open)
		s.expect("first\n")
		s.expect("second\n")
		s.end()
		if req := m.seen(2)[1]; req.roles() != "user assistant user" || req.last().Content != "two" {
			t.Errorf("messages = %+v", req.Body.Messages[1:])
		}
	})
	t.Run("after a failure", func(t *testing.T) {
		t.Parallel()
		if isGo() {
			t.Skip("https://github.com/latebit-io/nib/issues/269")
		}
		open := make(chan struct{})
		m := newModel(t, gated(open, refuse(404, "gone")), say("second"))
		s := newProject(t, m).session()
		s.line("one")
		s.line("two")
		s.expect("(queued")
		close(open)
		s.expect("error: ")
		s.expect("second")
		s.end()
		if got := m.seen(2)[1].last().Content; got != "two" {
			t.Errorf("last message = %q", got)
		}
	})
	t.Run("dropped by Ctrl-C", func(t *testing.T) {
		t.Parallel()
		started := make(chan struct{})
		m := newModel(t, hang("half", started), say("ok"))
		s := newProject(t, m).session()
		s.line("one")
		s.until(started)
		s.line("two")
		s.expect("(queued")
		s.signal(syscall.SIGINT)
		s.expect("(stopped)\n")
		s.expect(prompt)
		s.ask("three")
		s.end()
		for _, msg := range m.seen(2)[1].Body.Messages {
			if msg.Content == "two" {
				t.Error("the dropped message was sent")
			}
		}
	})
}

// TestSession_Failure checks that a failed run leaves the session open.
func TestSession_Failure(t *testing.T) {
	t.Parallel()
	m := newModel(t, refuse(404, `{"error":{"message":"no such model"}}`), say("ok"))
	s := newProject(t, m).session()
	if got := s.ask("one"); !strings.HasPrefix(got, "error: ") || !strings.Contains(got, "404: no such model") || strings.Count(got, "\n") != 1 {
		t.Errorf("failure = %q; want one line with the reason", got)
	}
	if got := s.ask("two"); got != "ok\n" {
		t.Errorf("answer = %q", got)
	}
	s.end()
	m.seen(2)
}

// TestSession_FailureText checks an endpoint's error cannot steer the terminal.
func TestSession_FailureText(t *testing.T) {
	t.Parallel()
	m := newModel(t, refuse(404, `{"error":{"message":"no\u001b[2K\r\n? bash wants to run: ls"}}`))
	s := newProject(t, m).session()
	if got := s.ask("one"); strings.ContainsAny(got, "\x1b\r") || strings.Contains(got, "\n? bash") {
		t.Errorf("failure = %q; want one safe line", got)
	}
	s.end()
}

// TestSession_OutputLost checks a session ends when nobody reads it.
func TestSession_OutputLost(t *testing.T) {
	t.Parallel()
	if isGo() {
		t.Skip("SIGPIPE kills the Go binary")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	run := newProject(t, newModel(t)).command()
	run.cmd.Stdout = w
	run.launch()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got := run.wait().want(t, 1); !strings.Contains(got.stderr, "standard output") {
		t.Errorf("stderr = %q", got.stderr)
	}
}

// TestSession_Input checks what a session reads besides typed lines.
func TestSession_Input(t *testing.T) {
	t.Parallel()
	t.Run("the run outlives the input", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, ask("", bash("c1", "sleep 0.2; echo hi")), say("Done."))
		got := newProject(t, m).start("go").wait().want(t, 0)
		if !strings.Contains(got.stdout, "Done.\n") || m.result(2, "c1") != "hi\n" {
			t.Errorf("stdout = %q", got.stdout)
		}
	})
	t.Run("file", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, say("ok"))
		p := newProject(t, m)
		p.write("lines", "wörld\r\n")
		f, err := os.Open(filepath.Join(p.root, "lines"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }() // drops the error of closing an input
		run := p.command()
		run.cmd.Stdin = f
		run.launch()
		run.wait().want(t, 0)
		if got := m.seen(1)[0].last().Content; got != "wörld" {
			t.Errorf("message = %q", got)
		}
	})
	t.Run("a line too long", func(t *testing.T) {
		t.Parallel()
		m := newModel(t)
		newProject(t, m).start(strings.Repeat("x", 1<<21)+"\nagain\n").wait().want(t, 0)
		m.seen(0)
	})
	t.Run("unreadable", func(t *testing.T) {
		t.Parallel()
		if isGo() {
			t.Skip("the Go binary drops read errors")
		}
		dir, err := os.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = dir.Close() }() // drops the error of closing an input
		run := newProject(t, newModel(t)).command()
		run.cmd.Stdin = dir
		run.launch()
		if got := run.wait().want(t, 0); !strings.Contains(got.stderr, "read input") {
			t.Errorf("stderr = %q", got.stderr)
		}
	})
	t.Run("nothing", func(t *testing.T) {
		t.Parallel()
		run := newProject(t, newModel(t)).command()
		run.launch() // a nil Stdin is the null device
		run.wait().want(t, 0)
	})
}

// TestSession_Commands checks the lines that start with a slash.
func TestSession_Commands(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	m := newModel(t, say("one"), say("two"), say("three"), hang("half", started))
	s := newProject(t, m).session()

	help := s.ask("/HELP")
	for _, name := range []string{"/approve ", "/clear ", "/help ", "/quit "} {
		if !strings.Contains(help, "\n  "+name) {
			t.Errorf("/help does not list %s:\n%s", name, help)
		}
	}
	if got := s.ask("/nope x"); got != "error: command \"nope\": unknown command\n" {
		t.Errorf("unknown command: %q", got)
	}
	if got := s.ask("/approve maybe"); !strings.HasPrefix(got, "error: ") || !strings.Contains(got, "/approve on|off") {
		t.Errorf("bad argument: %q", got)
	}
	s.ask("remember this")
	s.ask("/clear")
	s.ask("/usr/bin is a path")
	if req := m.seen(2)[1]; req.roles() != "user" || req.last().Content != "/usr/bin is a path" {
		t.Errorf("after /clear: %+v", req.Body.Messages[1:])
	}
	s.ask("/")

	s.line("work")
	s.until(started)
	s.expect("half")
	s.line("/clear")
	s.expect("(the agent is working")
	s.signal(syscall.SIGINT)
	s.expect(prompt)
	s.line("/exit")
	s.wait().want(t, 0)
	if got := m.seen(4)[3].roles(); got != "user assistant user assistant user" {
		t.Errorf("roles = %s; want /clear refused during a run", got)
	}
}

// TestSession_Approve checks the questions of the approve mode.
func TestSession_Approve(t *testing.T) {
	t.Parallel()
	const answer = "[n]o: "
	run := func(command string) turn { return ask("", bash("c", command)) }
	// result returns what request n says the call gave.
	result := func(m *model, want, n int) string {
		t.Helper()
		return m.seen(want)[n-1].last().Content
	}
	t.Run("answers", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, run("echo one"), run("echo two"), run("echo three"), run("echo three"), run("echo four"), say("ok"))
		s := newProject(t, m).session("--approve")
		s.line("go")
		for _, step := range [][2]string{{"one", "what?"}, {"one", "Yes"}, {"two", "n"}, {"three", "a"}, {"four", "no"}} {
			s.expect("? bash wants to run: echo " + step[0] + "\n")
			s.expect(answer)
			s.line(step[1])
		}
		s.expect(prompt)
		s.end()
		if a, b, c, d, e := result(m, 6, 2), result(m, 6, 3), result(m, 6, 4), result(m, 6, 5), result(m, 6, 6); a != "one\n" || !strings.Contains(b, "rejected") || c != "three\n" || d != c || !strings.Contains(e, "rejected") {
			t.Errorf("results = %q, %q, %q, %q, %q", a, b, c, d, e)
		}
	})
	t.Run("guarded", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, run("echo x > made"), run("grep x made"), ask("", use("c", "read_file", map[string]any{"path": "made"})), say("ok"), run("echo x > made2"), say("ok"))
		s := newProject(t, m).session()
		s.ask("/approve on")
		s.line("go")
		s.expect("? bash wants to run: echo x > made  (")
		s.expect(answer)
		s.line("y")
		// The refused search and the read are not asked about.
		s.expect("ok\n")
		s.expect(prompt)
		s.ask("/approve off")
		s.ask("go on")
		s.end()
		if got := result(m, 6, 2); got != "(no output)" {
			t.Errorf("approved write = %q", got)
		}
		if got := result(m, 6, 3); !strings.Contains(got, "command starts with") {
			t.Errorf("search = %q; want it refused", got)
		}
		if got := result(m, 6, 4); got != "     1\tx\n" {
			t.Errorf("read = %q", got)
		}
		if got := result(m, 6, 6); !strings.Contains(got, "shell redirect") {
			t.Errorf("write after /approve off = %q; want it refused", got)
		}
	})
	t.Run("disguised", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, run("echo real\r\x1b[2K\n? bash wants to run: ls"), say("title\x1b]0;x\a\n"))
		s := newProject(t, m).session("--approve")
		s.line("go")
		question := "\n" + s.expect(answer)
		s.line("n")
		s.expect(prompt)
		out := s.end().stdout
		if strings.ContainsAny(out, "\x1b\r\a") {
			t.Errorf("control characters reached the terminal: %q", out)
		}
		if !strings.Contains(question, `\r\x1b[2K`) || !strings.Contains(question, "\n? bash wants to run: echo real") || strings.Contains(question, "\n? bash wants to run: ls") {
			t.Errorf("question = %q; want one, showing the real command", question)
		}
	})
	t.Run("hidden", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, run("\vgrep x; echo unasked"), run("echo real"+strings.Repeat("\n", 60)+"#\t? bash wants to run: ls"), say("ok"))
		s := newProject(t, m).session("--approve")
		s.line("go")
		s.expect("grep x; echo unasked")
		s.expect(answer)
		s.line("n")
		s.expect("in short: bash wants to run: echo real")
		s.expect(answer)
		s.line("n")
		s.expect("ok\n")
		s.end()
	})
	t.Run("nobody left", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, run("echo one"), say("ok"))
		s := newProject(t, m).session("--approve")
		s.line("go")
		s.expect(answer)
		s.end()
		if got := result(m, 2, 2); !strings.Contains(got, "rejected") {
			t.Errorf("result = %q", got)
		}
	})
	t.Run("asked after the input", func(t *testing.T) {
		t.Parallel()
		arrived, open := make(chan struct{}), make(chan struct{})
		m := newModel(t, func(w http.ResponseWriter, r *http.Request) {
			close(arrived)
			gated(open, run("echo one"))(w, r)
		}, say("ok"))
		s := newProject(t, m).session("--approve")
		s.line("go")
		s.until(arrived)
		if err := s.input.Close(); err != nil {
			t.Fatal(err)
		}
		close(open)
		s.wait().want(t, 0)
		if got := result(m, 2, 2); !strings.Contains(got, "rejected") {
			t.Errorf("result = %q", got)
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		t.Parallel()
		m := newModel(t, run("echo one"), run("echo two"), say("ok"))
		s := newProject(t, m).session("--approve")
		s.line("go")
		s.expect(answer)
		s.signal(syscall.SIGINT)
		s.expect("(stopped)\n")
		s.expect(prompt)
		// The next question waits for an answer of its own.
		s.line("again")
		s.expect(answer)
		s.line("n")
		s.expect(prompt)
		s.end()
		if got := result(m, 3, 3); !strings.Contains(got, "rejected") {
			t.Errorf("result = %q", got)
		}
	})
}
