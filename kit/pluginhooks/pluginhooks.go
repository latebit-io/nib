// Package pluginhooks runs installed plugins' hooks as Claude Code does:
// around tool calls (as [kit.Hooks]), on a submitted prompt, when the
// agent or a subagent stops, and when a session starts and ends.
package pluginhooks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/hookmap"
	"github.com/latebit-io/nib/kit/hookrun"
	"github.com/latebit-io/nib/kit/hookspec"
	"github.com/latebit-io/nib/kit/internal/filecap"
	"github.com/latebit-io/nib/kit/pluginstore"
	"github.com/latebit-io/nib/kit/tools/files"
	"github.com/latebit-io/nib/kit/tools/todo"
)

// promptTimeout bounds a UserPromptSubmit hook that sets no timeout, as
// Claude Code does: the person waits on it.
const promptTimeout = 30 * time.Second

// maxHooksFile caps one plugin's hooks file.
const maxHooksFile = 1 << 20

// Source is one plugin's hooks.
type Source struct {
	// Plugin is the plugin's id, for messages.
	Plugin string
	// Config is the parsed hooks file.
	Config hookspec.Config
	// Env is what the plugin's hooks also see: its root and data
	// directories, under nib's names and Claude Code's.
	Env map[string]string
}

// FromPlugins loads the hooks of the trusted plugins among active; one
// that is not trusted runs none, since hooks are shell commands, and the
// caller says so. A file that cannot be used is reported; the rest load.
func FromPlugins(store *pluginstore.Store, active []pluginstore.ActivePlugin) ([]Source, []error) {
	var sources []Source
	var errs []error
	for _, p := range active {
		if !p.Trusted {
			continue
		}
		data, err := filecap.Read(p.HooksConfigPath, maxHooksFile, "hooks file")
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("plugin %s: %w", p.ID, err))
			continue
		}
		cfg, err := hookspec.Parse(data)
		if err != nil {
			errs = append(errs, fmt.Errorf("plugin %s: %w", p.ID, err))
			continue
		}
		for _, u := range cfg.Unsupported() {
			errs = append(errs, fmt.Errorf("plugin %s: %s hook left out: %s", p.ID, u.Event, u.Reason))
		}
		env := map[string]string{}
		setBoth(env, "PLUGIN_ROOT", store.SourceDir(p.ID))
		setBoth(env, "PLUGIN_DATA", store.DataDir(p.ID))
		sources = append(sources, Source{Plugin: p.ID, Config: cfg, Env: env})
	}
	return sources, errs
}

// Dispatcher runs the hooks of every source. A nil *Dispatcher runs nothing.
type Dispatcher struct {
	dir     string // the project root: hooks run here
	session string
	sources []Source

	mu     sync.Mutex
	passed map[string]string // calls PreToolUse let through, with the context it added
	ask    Asker
	judge  func(context.Context, kit.BeforeToolCallInput) (kit.BeforeToolCallResult, error)
	log    string                    // the transcript file, or "" for none
	wanted string                    // the transcript asked for, kept until there are hooks
	say    func(plugin, text string) // where a hook's note for the person goes
}

// Asker puts a hook's question about a call to the person. asked is
// false when the session has nobody to ask.
type Asker func(ctx context.Context, c kit.BeforeToolCallInput, reason string) (allowed, asked bool, err error)

// logged is where a hook's note goes when no frontend takes it.
func logged(plugin, text string) { slog.Info("a hook's note", "plugin", plugin, "note", text) }

// SetMessenger sets where a hook's note for the person (systemMessage)
// is shown, with the plugin it came from. Without one it is logged.
func (d *Dispatcher) SetMessenger(say func(plugin, text string)) {
	if d == nil || say == nil {
		return
	}
	d.mu.Lock()
	d.say = say
	d.mu.Unlock()
}

// nobody is the [Asker] of a session with nobody to ask.
func nobody(context.Context, kit.BeforeToolCallInput, string) (allowed, asked bool, err error) {
	return false, false, nil
}

// SetJudge sets what decides on a call whose arguments a hook wrote: the
// host's own check let through the ones the model gave, not these.
func (d *Dispatcher) SetJudge(judge func(context.Context, kit.BeforeToolCallInput) (kit.BeforeToolCallResult, error)) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.judge = judge
	d.mu.Unlock()
}

// SetAsker sets who answers a hook that asks about a call. Without one
// such a call is refused.
func (d *Dispatcher) SetAsker(ask Asker) {
	if d == nil || ask == nil {
		return
	}
	d.mu.Lock()
	d.ask = ask
	d.mu.Unlock()
}

// setBoth sets a variable under nib's name, which an installed plugin
// reads, and Claude Code's, which a program the plugin runs may read.
func setBoth(env map[string]string, name, value string) {
	env[brand.EnvPrefix+name] = value
	env["CLAUDE_"+name] = value
}

// New returns a dispatcher for sources, run in dir (CLAUDE_PROJECT_DIR)
// for the session named sessionID.
func New(dir, sessionID string, sources []Source) *Dispatcher {
	d := &Dispatcher{dir: dir, session: sessionID, passed: map[string]string{}, ask: nobody, say: logged}
	d.SetSources(sources)
	return d
}

// SetSources replaces the hooks the dispatcher runs, as when a plugin is
// switched during a session. A transcript asked for while there were
// none starts now.
func (d *Dispatcher) SetSources(sources []Source) {
	if d == nil {
		return
	}
	withDir := make([]Source, len(sources))
	for i, s := range sources {
		env := map[string]string{}
		setBoth(env, "PROJECT_DIR", d.dir)
		maps.Copy(env, s.Env)
		s.Env = env
		withDir[i] = s
	}
	d.mu.Lock()
	d.sources = withDir
	wanted := d.wanted
	d.mu.Unlock()
	if wanted != "" {
		d.SetTranscript(wanted)
	}
}

// hooked returns the sources as they are now.
func (d *Dispatcher) hooked() []Source {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sources
}

// has reports whether any hook listens for ev.
func (d *Dispatcher) has(ev hookspec.Event) bool {
	if d == nil {
		return false
	}
	for _, s := range d.hooked() {
		if len(s.Config.Hooks[ev]) > 0 {
			return true
		}
	}
	return false
}

// Hooks returns the tool-call hooks: PreToolUse before each call, and
// PostToolUse after one that ran. None when no hook is about tools
// and no transcript is kept.
func (d *Dispatcher) Hooks() kit.Hooks {
	if !d.has(hookspec.PreToolUse) && !d.has(hookspec.PostToolUse) && d.transcript() == "" {
		return kit.Hooks{}
	}
	return kit.Hooks{BeforeToolCall: d.before, AfterToolCall: d.after}
}

// job is one hook to run, with its plugin's environment.
type job struct {
	hook   hookspec.Hook
	plugin string
	env    map[string]string
}

// jobs are the runnable hooks of ev whose matcher fits subject: a tool
// name (matched by Claude Code's names too), why a session starts or
// ends, a subagent's type, or a notification's type. Events without one
// ignore the matcher.
func (d *Dispatcher) jobs(ev hookspec.Event, subject string) []job {
	if d == nil {
		return nil
	}
	var out []job
	for _, s := range d.hooked() {
		for _, g := range s.Config.Hooks[ev] {
			switch ev {
			case hookspec.PreToolUse, hookspec.PostToolUse:
				if !hookmap.Matches(g, subject) {
					continue
				}
			case hookspec.SessionStart, hookspec.SessionEnd, hookspec.SubagentStop, hookspec.Notification:
				if !g.Matches(subject) {
					continue
				}
			}
			for _, h := range g.Hooks {
				if h.Runnable() {
					out = append(out, job{hook: h, plugin: s.Plugin, env: s.Env})
				}
			}
		}
	}
	return out
}

// run runs every hook of ev that fits subject (see jobs), all at once as
// Claude Code does. fill completes the input, built only when a hook
// runs. Failures are logged and do not block.
func (d *Dispatcher) run(ctx context.Context, ev hookspec.Event, subject string, timeout time.Duration, fill func(*hookrun.Input)) []hookrun.Result {
	return d.runJobs(ctx, ev, d.jobs(ev, subject), timeout, fill)
}

// runJobs runs jobs for ev at once and returns their results in order.
func (d *Dispatcher) runJobs(ctx context.Context, ev hookspec.Event, jobs []job, timeout time.Duration, fill func(*hookrun.Input)) []hookrun.Result {
	if len(jobs) == 0 {
		return nil
	}
	in := hookrun.Input{SessionID: d.session, TranscriptPath: d.transcript(), Cwd: d.dir, HookEventName: string(ev)}
	if fill != nil {
		fill(&in)
	}
	results := make([]hookrun.Result, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		runner := hookrun.Runner{Timeout: timeout, Dir: d.dir, Env: j.env}
		wg.Go(func() { results[i] = runner.Run(ctx, j.hook, in) })
	}
	wg.Wait()
	d.mu.Lock()
	say := d.say
	d.mu.Unlock()
	for i, r := range results {
		if r.Err != nil {
			slog.Warn("pluginhooks: hook failed", "plugin", jobs[i].plugin, "event", ev, "err", r.Err)
		}
		if text := strings.TrimSpace(r.Message); text != "" {
			say(jobs[i].plugin, text)
		}
	}
	return results
}

// strongest combines the decisions of hooks that ran together: a deny
// wins over an ask, an ask over an allow, as in Claude Code.
func strongest(results []hookrun.Result) (decision hookrun.Decision, reason string) {
	rank := map[hookrun.Decision]int{hookrun.Proceed: 0, hookrun.Allow: 1, hookrun.Ask: 2, hookrun.Deny: 3}
	decision = hookrun.Proceed
	for _, r := range results {
		if rank[r.Decision] > rank[decision] {
			decision, reason = r.Decision, r.Reason
		}
	}
	return decision, reason
}

// stopped returns the reason of the first hook that asked to end the
// work ("continue": false).
func stopped(results []hookrun.Result) (reason string, ok bool) {
	for _, r := range results {
		if r.Stop {
			return cmp.Or(r.StopReason, r.Reason, "a hook ended the work"), true
		}
	}
	return "", false
}

// contexts joins what the hooks added for the model.
func contexts(results []hookrun.Result) string {
	var parts []string
	for _, r := range results {
		if c := strings.TrimSpace(r.Context); c != "" {
			parts = append(parts, c)
		}
	}
	return strings.Join(parts, "\n")
}

func (d *Dispatcher) before(ctx context.Context, c kit.BeforeToolCallInput) (kit.BeforeToolCallResult, error) {
	var results []hookrun.Result
	for _, input := range ccInputs(c.Name, c.Args) {
		results = append(results, d.run(ctx, hookspec.PreToolUse, c.Name, 0, func(in *hookrun.Input) {
			in.ToolName, in.ToolInput, in.ToolUseID = ccName(c.Name), input, c.CallID
		})...)
	}
	if reason, ok := stopped(results); ok {
		return kit.BeforeToolCallResult{Block: true, Reason: "A hook stopped the work here: " + reason}, nil
	}
	decision, reason := strongest(results)
	if decision == hookrun.Deny {
		return kit.BeforeToolCallResult{Block: true, Reason: "A hook blocked this call: " + cmp.Or(reason, "no reason given")}, nil
	}
	// Arguments a hook gives are what the person is asked about and what runs.
	args := updated(c.Name, results)
	if args != nil {
		c.Args = *args
	}
	if decision == hookrun.Ask {
		reason = cmp.Or(reason, "no reason given")
		d.mu.Lock()
		ask := d.ask
		d.mu.Unlock()
		allowed, asked, err := ask(ctx, c, reason)
		if err != nil {
			return kit.BeforeToolCallResult{}, err
		}
		switch {
		case !asked:
			// Nobody to ask: refusing is the safe side.
			return kit.BeforeToolCallResult{Block: true, Reason: "A hook wants the person to approve this call, which this session cannot ask: " + reason}, nil
		case !allowed:
			return kit.BeforeToolCallResult{Block: true, Reason: "The person rejected this call, which a hook asked about: " + reason}, nil
		}
	}
	d.mu.Lock()
	judge := d.judge
	d.mu.Unlock()
	// A person who was just asked saw these arguments; otherwise the host
	// decides on them before the call counts as let through.
	if args != nil && decision != hookrun.Ask && judge != nil {
		if res, err := judge(ctx, c); err != nil || res.Block {
			return res, err
		}
	}
	d.mu.Lock()
	d.passed[c.CallID] = contexts(results)
	d.mu.Unlock()
	return kit.BeforeToolCallResult{Args: args}, nil
}

// updated returns the arguments a hook gave the call in place of its
// own (updatedInput, the whole input), in nib's names; nil when none
// did. Among several the last one given stands.
func updated(tool string, results []hookrun.Result) *string {
	var args *string
	for _, r := range results {
		if len(r.UpdatedInput) == 0 || string(r.UpdatedInput) == "null" {
			continue
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(r.UpdatedInput, &obj); err != nil {
			slog.Warn("pluginhooks: a hook's updatedInput is not an object; ignored", "tool", tool, "err", err)
			continue
		}
		// The file tools take path where Claude Code says file_path.
		if path, ok := obj["file_path"]; ok && fileTool(tool) {
			obj["path"] = path
			delete(obj, "file_path")
		}
		// A patch is its text: what its hooks were shown beside it is not sent
		// back, and a rewrite of only that leaves the patch as it was.
		if tool == files.PatchName {
			delete(obj, "file_path")
			delete(obj, "edits")
			if _, ok := obj["input"]; !ok {
				slog.Warn("pluginhooks: a hook rewrote a patch's edits, which nib cannot apply; ignored")
				continue
			}
		}
		data, err := json.Marshal(obj)
		if err != nil {
			slog.Warn("pluginhooks: a hook's updatedInput; ignored", "tool", tool, "err", err)
			continue
		}
		text := string(data)
		args = &text
	}
	return args
}

// fileTool reports whether tool is one whose path Claude Code names
// file_path.
func fileTool(tool string) bool {
	switch ccName(tool) {
	case "Read", "Write", "Edit":
		return true
	}
	return false
}

func (d *Dispatcher) after(ctx context.Context, c kit.AfterToolCallInput) (kit.AfterToolCallResult, error) {
	d.mu.Lock()
	notes, ran := d.passed[c.CallID]
	delete(d.passed, c.CallID)
	d.mu.Unlock()
	// A call that was blocked did not run: Claude Code fires no PostToolUse for it.
	if !ran {
		return kit.AfterToolCallResult{}, nil
	}
	d.record(c)
	var results []hookrun.Result
	for _, input := range ccInputs(c.Name, c.Args) {
		results = append(results, d.run(ctx, hookspec.PostToolUse, c.Name, 0, func(in *hookrun.Input) {
			in.ToolName, in.ToolInput, in.ToolUseID = ccName(c.Name), input, c.CallID
			in.ToolResponse = ccResponse(c.Name, c.Args, c.Result)
		})...)
	}
	var added []string
	if notes != "" {
		added = append(added, notes)
	}
	// The call already ran: a block can only tell the model why.
	if decision, reason := strongest(results); decision == hookrun.Deny {
		added = append(added, "A hook objected to this call: "+cmp.Or(reason, "no reason given"))
	}
	if text := contexts(results); text != "" {
		added = append(added, text)
	}
	// What a hook gives in place of the output is what the model reads; the
	// tool has run all the same.
	output, replaced := replacement(results)
	if len(added) == 0 && !replaced {
		return kit.AfterToolCallResult{}, nil
	}
	if !replaced {
		output = c.Result.Content
	}
	if len(added) > 0 {
		output += "\n\n" + strings.Join(added, "\n")
	}
	res := kit.AfterToolCallResult{Content: &output}
	// A hook's output replaces the tool's whole: its pictures go with its text.
	if replaced {
		res.Media = &kit.Media{}
	}
	return res, nil
}

// replacement returns the output a hook gave for the tool's own, as text;
// the last one given stands. A string is taken as it is, a shell result
// by its stdout and stderr, and any other shape as its JSON.
func replacement(results []hookrun.Result) (text string, ok bool) {
	for _, r := range results {
		if len(r.UpdatedOutput) == 0 || string(r.UpdatedOutput) == "null" {
			continue
		}
		var shell struct {
			Stdout *string `json:"stdout"`
			Stderr string  `json:"stderr"`
		}
		switch {
		case json.Unmarshal(r.UpdatedOutput, &text) == nil:
		case json.Unmarshal(r.UpdatedOutput, &shell) == nil && shell.Stdout != nil:
			text = strings.TrimSpace(*shell.Stdout + "\n" + shell.Stderr)
		default:
			text = string(r.UpdatedOutput)
		}
		ok = true
	}
	return text, ok
}

// BlockedError is a prompt a hook did not let through.
type BlockedError struct{ Reason string }

// Error implements error.
func (e *BlockedError) Error() string {
	return "a hook blocked the prompt: " + cmp.Or(e.Reason, "no reason given")
}

// Prompt runs the UserPromptSubmit hooks on what the person typed and
// returns the prompt to send, with any context the hooks added. A hook
// that blocks, or ends the work, returns a [*BlockedError].
func (d *Dispatcher) Prompt(ctx context.Context, prompt string) (string, error) {
	results := d.run(ctx, hookspec.UserPromptSubmit, "", promptTimeout, func(in *hookrun.Input) { in.Prompt = prompt })
	if reason, ok := stopped(results); ok {
		return "", &BlockedError{Reason: reason}
	}
	if decision, reason := strongest(results); decision == hookrun.Deny {
		return "", &BlockedError{Reason: reason}
	}
	if text := contexts(results); text != "" {
		return prompt + "\n\n" + text, nil
	}
	return prompt, nil
}

// SessionStart runs the SessionStart hooks; source is why the session
// starts, such as "startup". It returns the context they add.
func (d *Dispatcher) SessionStart(ctx context.Context, source string) string {
	return contexts(d.run(ctx, hookspec.SessionStart, source, 0, func(in *hookrun.Input) { in.Source = source }))
}

// SessionStartOf runs the session-start hooks of one plugin, for one
// switched on while the session runs, and returns their context.
func (d *Dispatcher) SessionStartOf(ctx context.Context, plugin, source string) string {
	jobs := slices.DeleteFunc(d.jobs(hookspec.SessionStart, source), func(j job) bool { return j.plugin != plugin })
	return contexts(d.runJobs(ctx, hookspec.SessionStart, jobs, 0, func(in *hookrun.Input) { in.Source = source }))
}

// SessionEnd runs the SessionEnd hooks for their side effects.
func (d *Dispatcher) SessionEnd(ctx context.Context, reason string) {
	d.run(ctx, hookspec.SessionEnd, reason, 0, func(in *hookrun.Input) { in.Reason = reason })
	d.dropTranscript()
}

// Stop runs the Stop hooks when the agent has finished answering. A block
// returns its reason, to send next; ending the work ("continue": false)
// wins over that. active says the agent is going on because of one.
func (d *Dispatcher) Stop(ctx context.Context, last string, active bool) string {
	results := d.run(ctx, hookspec.Stop, "", 0, func(in *hookrun.Input) {
		in.LastAssistantMessage, in.StopHookActive = last, &active
	})
	if _, halt := stopped(results); halt {
		return ""
	}
	if decision, reason := strongest(results); decision == hookrun.Deny {
		return cmp.Or(reason, "Keep going.")
	}
	return ""
}

// SubagentStop runs the SubagentStop hooks after a subagent of type
// agentType finished, for their side effects.
func (d *Dispatcher) SubagentStop(ctx context.Context, agentType, last string) {
	d.run(ctx, hookspec.SubagentStop, agentType, 0, func(in *hookrun.Input) {
		in.AgentType, in.LastAssistantMessage = agentType, last
	})
}

// Notification runs the Notification hooks of kind, such as
// permission_prompt, for their side effects: they cannot block anything.
func (d *Dispatcher) Notification(ctx context.Context, kind, message string) {
	d.run(ctx, hookspec.Notification, kind, 0, func(in *hookrun.Input) {
		in.NotificationType, in.Message = kind, message
	})
}

// ccResponse shapes a tool's result as a hook expects it: a shell result
// as an object with its stdout (nib's shell has one stream), a to-do list
// that was set as that list; other results, and failures, stay text.
func ccResponse(tool, args string, result kit.ToolResult) any {
	content := result.Content
	switch ccName(tool) {
	case "Bash":
		return map[string]any{"stdout": content, "stderr": "", "interrupted": false, "isImage": false}
	case "TodoWrite":
		if result.IsError {
			return content
		}
		// The list as set; the one before is not kept, so it is not given.
		if items, err := todo.Parse(args); err == nil {
			return map[string]any{"newTodos": items}
		}
	}
	return content
}

// ccName is the name a hook knows a tool by: Claude Code's, where nib's
// tool has one.
func ccName(tool string) string {
	if cc, ok := hookmap.CCName(tool); ok {
		return cc
	}
	return tool
}

// ccInput passes a call's arguments as Claude Code names them: nib's file
// tools say path for file_path. file_path is always the path the tool
// uses, never one the call sets beside it: a hook judges the file read.
func ccInput(tool, args string) json.RawMessage { return ccInputs(tool, args)[0] }

// ccInputs is the input of each run of a tool's hooks. A patch has one
// for each file it changes, shaped as Claude Code's MultiEdit: a hook
// that guards a path or reads the edits sees every file.
func ccInputs(tool, args string) []json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(args), &obj) != nil {
		return []json.RawMessage{quoted(args)}
	}
	var shaped []map[string]json.RawMessage
	switch {
	case fileTool(tool):
		if path, ok := obj["path"]; ok {
			obj["file_path"] = path
		}
		shaped = append(shaped, obj)
	case tool == files.PatchName:
		for _, file := range files.PatchEdits(args) {
			edits := make([]map[string]string, len(file.Edits))
			for i, e := range file.Edits {
				edits[i] = map[string]string{"old_string": e[0], "new_string": e[1]}
			}
			one := maps.Clone(obj)
			one["file_path"] = quoted(file.Path)
			if data, err := json.Marshal(edits); err == nil { // strings always encode
				one["edits"] = data
			}
			shaped = append(shaped, one)
		}
	}
	var out []json.RawMessage
	for _, one := range shaped {
		if data, err := json.Marshal(one); err == nil {
			out = append(out, data)
		}
	}
	if len(out) == 0 {
		return []json.RawMessage{json.RawMessage(args)}
	}
	return out
}

// quoted encodes text as a JSON string.
func quoted(text string) json.RawMessage {
	data, err := json.Marshal(text)
	if err != nil {
		return json.RawMessage(`""`) // a Go string always encodes
	}
	return data
}
