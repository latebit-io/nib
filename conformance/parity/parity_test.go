// Package parity checks a nib binary from outside, over loopback.
package parity

import (
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// envBinary names the binary to check; unset builds cmd/nib.
const envBinary = "NIB_BIN"

// binary is the nib under test, set by TestMain.
var binary string

func TestMain(m *testing.M) {
	code, err := run(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, "parity:", err)
		code = 1
	}
	os.Exit(code)
}

// run finds or builds the binary, then runs the tests.
func run(m *testing.M) (code int, err error) {
	if binary = os.Getenv(envBinary); binary != "" {
		if !filepath.IsAbs(binary) {
			return 0, fmt.Errorf("%s=%s: want an absolute path", envBinary, binary)
		}
		if _, err := os.Stat(binary); err != nil {
			return 0, fmt.Errorf("%s: %w", envBinary, err)
		}
		return m.Run(), nil
	}
	dir, err := os.MkdirTemp("", "nib-parity-")
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	binary = filepath.Join(dir, "nib")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = filepath.Join("..", "..", "cmd", "nib")
	if out, err := build.CombinedOutput(); err != nil {
		return 0, fmt.Errorf("build cmd/nib: %w\n%s", err, out)
	}
	return m.Run(), nil
}

// isGo reports whether the binary under test is Go.
func isGo() bool {
	_, err := buildinfo.ReadFile(binary)
	return err == nil
}

// project is one working directory with its own home.
type project struct {
	t     *testing.T
	root  string
	env   []string
	model *model
}

// newProject makes an empty project whose model is m.
func newProject(t *testing.T, m *model) *project {
	t.Helper()
	// The tools print the root with symlinks resolved.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	return &project{t: t, root: root, model: m, env: []string{
		"PATH=" + os.Getenv("PATH"),
		"TMPDIR=" + os.TempDir(),
		"HOME=" + home,
		"NIB_CONFIG_DIR=" + filepath.Join(home, "nib"),
		"NIB_MEMORY=off",
		"LLM_API_KEY=test-key",
		"LLM_MODEL=test-model",
		"LLM_BASE_URL=" + m.URL + "/v1",
	}}
}

// byName has the project reach its model as localhost.
func (p *project) byName() *project {
	p.env = append(p.env, "LLM_BASE_URL="+strings.Replace(p.model.URL, "127.0.0.1", "localhost", 1)+"/v1")
	return p
}

// write puts a file in the project.
func (p *project) write(name, content string) {
	p.t.Helper()
	path := filepath.Join(p.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

// outcome is a finished run.
type outcome struct {
	stdout, stderr string
	code           int
}

// screen collects output and tells of each addition.
type screen struct {
	grew chan struct{} // holds one token after new output

	mu   sync.Mutex // guards the fields below
	text string
	read int // bytes take has returned
}

func newScreen() *screen { return &screen{grew: make(chan struct{}, 1)} }

// Write implements [io.Writer] and never fails.
func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.text += string(p)
	s.mu.Unlock()
	select {
	case s.grew <- struct{}{}:
	default:
	}
	return len(p), nil
}

// String returns everything written so far.
func (s *screen) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text
}

// take returns the unread output before mark, reading past it.
func (s *screen) take(mark string) (before string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before, _, ok = strings.Cut(s.text[s.read:], mark)
	if ok {
		s.read += len(before) + len(mark)
	}
	return before, ok
}

// process is a started run.
type process struct {
	t              *testing.T
	cmd            *exec.Cmd
	stdout, stderr *screen
	exited         chan struct{} // closed once waitErr is set
	waitErr        error
}

// command prepares the binary to run in the project.
func (p *project) command(args ...string) *process {
	run := &process{
		t: p.t, cmd: exec.CommandContext(p.t.Context(), binary, args...),
		stdout: newScreen(), stderr: newScreen(), exited: make(chan struct{}),
	}
	run.cmd.Dir, run.cmd.Env = p.root, p.env
	run.cmd.Stdout, run.cmd.Stderr = run.stdout, run.stderr
	return run
}

// launch starts the prepared command.
func (r *process) launch() {
	r.t.Helper()
	if err := r.cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	go func() {
		defer close(r.exited)
		r.waitErr = r.cmd.Wait()
	}()
}

// start launches the binary with stdin as its input.
func (p *project) start(stdin string, args ...string) *process {
	p.t.Helper()
	run := p.command(args...)
	run.cmd.Stdin = strings.NewReader(stdin)
	run.launch()
	return run
}

// session is a run with a person at its input.
type session struct {
	*process
	input io.WriteCloser
}

// session starts one and waits for its first prompt.
func (p *project) session(args ...string) *session {
	p.t.Helper()
	run := p.command(args...)
	input, err := run.cmd.StdinPipe()
	if err != nil {
		p.t.Fatal(err)
	}
	run.launch()
	s := &session{run, input}
	s.expect(prompt)
	return s
}

// prompt is what a session shows before a line.
const prompt = "> "

// line types text and Enter.
func (s *session) line(text string) {
	s.t.Helper()
	if _, err := io.WriteString(s.input, text+"\n"); err != nil {
		s.t.Fatal(err)
	}
}

// ask types text and returns what the session answers.
func (s *session) ask(text string) string {
	s.t.Helper()
	s.line(text)
	return s.expect(prompt)
}

// expect waits for mark and returns the output before it.
func (s *session) expect(mark string) string {
	s.t.Helper()
	for {
		if before, ok := s.stdout.take(mark); ok {
			return before
		}
		select {
		case <-s.stdout.grew:
		case <-s.exited:
			if before, ok := s.stdout.take(mark); ok {
				return before
			}
			s.t.Fatalf("ended without printing %q\nstdout: %s\nstderr: %s", mark, s.stdout, s.stderr)
		}
	}
}

// end closes the input and waits for a clean exit.
func (s *session) end() outcome {
	s.t.Helper()
	if err := s.input.Close(); err != nil {
		s.t.Fatal(err)
	}
	return s.wait().want(s.t, 0)
}

// until waits for ready; the run ending first fails it.
func (r *process) until(ready <-chan struct{}) {
	r.t.Helper()
	select {
	case <-ready:
	case <-r.exited:
		r.t.Fatalf("ended too early: %+v", r.wait())
	}
}

// signal sends sig to the run.
func (r *process) signal(sig os.Signal) {
	r.t.Helper()
	if err := r.cmd.Process.Signal(sig); err != nil {
		r.t.Fatal(err)
	}
}

// wait returns the outcome; a signal's death is code -1.
func (r *process) wait() outcome {
	r.t.Helper()
	<-r.exited
	if r.waitErr != nil {
		if _, ok := errors.AsType[*exec.ExitError](r.waitErr); !ok {
			r.t.Fatal(r.waitErr)
		}
	}
	return outcome{r.stdout.String(), r.stderr.String(), r.cmd.ProcessState.ExitCode()}
}

// nib runs the binary to its end.
func (p *project) nib(args ...string) outcome {
	p.t.Helper()
	return p.start("", args...).wait()
}

// want fails the test unless the run ended with code.
func (o outcome) want(t *testing.T, code int) outcome {
	t.Helper()
	if o.code != code {
		t.Fatalf("exit %d; want %d\nstdout: %s\nstderr: %s", o.code, code, o.stdout, o.stderr)
	}
	return o
}

// report is what --output json prints.
type report struct {
	Success bool     `json:"success"`
	Summary string   `json:"summary"`
	Errors  []string `json:"errors"`
}

// report decodes the run's JSON result.
func (o outcome) report(t *testing.T) report {
	t.Helper()
	var r report
	if err := json.Unmarshal([]byte(o.stdout), &r); err != nil {
		t.Fatalf("result: %v\nstdout: %s\nstderr: %s", err, o.stdout, o.stderr)
	}
	return r
}
