// Package pluginhooks runs installed plugins' hooks.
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

// promptTimeout bounds a UserPromptSubmit hook that sets no timeout.
const promptTimeout = 30 * time.Second

// maxHooksFile caps one plugin's hooks file.
const maxHooksFile = 1 << 20

// Source is one plugin's hooks.
type Source struct {
	// Plugin is the plugin's id, for messages.
	Plugin string
	// Config is the parsed hooks file.
	Config hookspec.Config
	// Env holds extra variables the plugin's hooks see.
	Env map[string]string
}

// FromPlugins loads hooks of the trusted plugins among active.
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

// Dispatcher runs the hooks of every source.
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

// Asker asks the person a hook's question about a call.
type Asker func(ctx context.Context, c kit.BeforeToolCallInput, reason string) (allowed, asked bool, err error)

// logged writes a hook's note to the log.
func logged(plugin, text string) { slog.Info("a hook's note", "plugin", plugin, "note", text) }

// SetMessenger sets where a hook's systemMessage note is shown.
func (d *Dispatcher) SetMessenger(say func(plugin, text string)) {
	if d == nil || say == nil {
		return
	}
	d.mu.Lock()
	d.say = say
	d.mu.Unlock()
}

// nobody is the [Asker] when a session cannot ask.
func nobody(context.Context, kit.BeforeToolCallInput, string) (allowed, asked bool, err error) {
	return false, false, nil
}

// SetJudge sets who decides on calls with hook-written arguments.
func (d *Dispatcher) SetJudge(judge func(context.Context, kit.BeforeToolCallInput) (kit.BeforeToolCallResult, error)) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.judge = judge
	d.mu.Unlock()
}

// SetAsker sets who answers hooks that ask about calls.
func (d *Dispatcher) SetAsker(ask Asker) {
	if d == nil || ask == nil {
		return
	}
	d.mu.Lock()
	d.ask = ask
	d.mu.Unlock()
}

// setBoth sets value under nib's name and Claude Code's.
func setBoth(env map[string]string, name, value string) {
	env[brand.EnvPrefix+name] = value
	env["CLAUDE_"+name] = value
}

// New returns a dispatcher for sources, run in dir.
func New(dir, sessionID string, sources []Source) *Dispatcher {
	d := &Dispatcher{dir: dir, session: sessionID, passed: map[string]string{}, ask: nobody, say: logged}
	d.SetSources(sources)
	return d
}

// SetSources replaces the hooks the dispatcher runs.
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

// Hooks returns the tool-call hooks: PreToolUse and PostToolUse.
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

// jobs returns ev's runnable hooks whose matcher fits subject.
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

// run runs ev's hooks that fit subject concurrently.
func (d *Dispatcher) run(ctx context.Context, ev hookspec.Event, subject string, timeout time.Duration, fill func(*hookrun.Input)) []hookrun.Result {
	return d.runJobs(ctx, ev, d.jobs(ev, subject), timeout, fill)
}

// runJobs runs jobs concurrently and returns results in order.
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

// strongest combines decisions: deny beats ask, ask beats allow.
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

// stopped returns the first hook's reason to end work.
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
	// Arguments a hook gives replace the call's.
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
	// Unasked hook-written arguments go before the host's judge.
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

// updated returns the last hook-given arguments in nib's names.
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
		// A patch's file_path and edits are not sent back.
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

// fileTool reports whether hooks see tool's path as file_path.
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
	// A blocked call gets no PostToolUse.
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
	// A deny adds its reason for the model.
	if decision, reason := strongest(results); decision == hookrun.Deny {
		added = append(added, "A hook objected to this call: "+cmp.Or(reason, "no reason given"))
	}
	if text := contexts(results); text != "" {
		added = append(added, text)
	}
	// A hook's replacement output is what the model reads.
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
	// A replaced output drops the tool's media too.
	if replaced {
		res.Media = &kit.Media{}
	}
	return res, nil
}

// replacement returns the last hook-given output, as text.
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

// Prompt runs the UserPromptSubmit hooks on the person's prompt.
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

// SessionStart runs the SessionStart hooks and returns their context.
func (d *Dispatcher) SessionStart(ctx context.Context, source string) string {
	return contexts(d.run(ctx, hookspec.SessionStart, source, 0, func(in *hookrun.Input) { in.Source = source }))
}

// SessionStartOf runs one plugin's session-start hooks, returning their context.
func (d *Dispatcher) SessionStartOf(ctx context.Context, plugin, source string) string {
	jobs := slices.DeleteFunc(d.jobs(hookspec.SessionStart, source), func(j job) bool { return j.plugin != plugin })
	return contexts(d.runJobs(ctx, hookspec.SessionStart, jobs, 0, func(in *hookrun.Input) { in.Source = source }))
}

// SessionEnd runs the SessionEnd hooks for their side effects.
func (d *Dispatcher) SessionEnd(ctx context.Context, reason string) {
	d.run(ctx, hookspec.SessionEnd, reason, 0, func(in *hookrun.Input) { in.Reason = reason })
	d.dropTranscript()
}

// Stop runs the Stop hooks after the agent answers.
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

// SubagentStop runs the SubagentStop hooks after a subagent finishes.
func (d *Dispatcher) SubagentStop(ctx context.Context, agentType, last string) {
	d.run(ctx, hookspec.SubagentStop, agentType, 0, func(in *hookrun.Input) {
		in.AgentType, in.LastAssistantMessage = agentType, last
	})
}

// Notification runs the Notification hooks of kind.
func (d *Dispatcher) Notification(ctx context.Context, kind, message string) {
	d.run(ctx, hookspec.Notification, kind, 0, func(in *hookrun.Input) {
		in.NotificationType, in.Message = kind, message
	})
}

// ccResponse shapes a tool's result as hooks expect it.
func ccResponse(tool, args string, result kit.ToolResult) any {
	content := result.Content
	switch ccName(tool) {
	case "Bash":
		return map[string]any{"stdout": content, "stderr": "", "interrupted": false, "isImage": false}
	case "TodoWrite":
		if result.IsError {
			return content
		}
		// Gives the list as set, without the one before.
		if items, err := todo.Parse(args); err == nil {
			return map[string]any{"newTodos": items}
		}
	}
	return content
}

// ccName returns the name hooks know a tool by.
func ccName(tool string) string {
	if cc, ok := hookmap.CCName(tool); ok {
		return cc
	}
	return tool
}

// ccInput returns a call's arguments under Claude Code's names.
func ccInput(tool, args string) json.RawMessage { return ccInputs(tool, args)[0] }

// ccInputs returns one input per run of tool's hooks.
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
