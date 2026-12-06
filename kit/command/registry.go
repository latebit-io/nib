package command

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

// ErrUnknownCommand reports a slash command with no registered name.
var ErrUnknownCommand = errors.New("unknown command")

// ErrTurnInFlight reports a dispatch refused while a turn runs.
var ErrTurnInFlight = errors.New("turn in flight")

// ErrInvalidCommandShape reports a Command neither [HandlerCommand] nor [PromptCommand].
var ErrInvalidCommandShape = errors.New("invalid command shape")

// ErrCollision reports a name registered twice by one kind.
var ErrCollision = errors.New("registration collision")

// ErrReserved reports a loaded command taking a built-in's name.
var ErrReserved = errors.New("name held by a built-in command")

// CommandError wraps an error with its command's name.
type CommandError struct {
	// Name is the canonical command name: lowercase, no slash.
	Name string

	// Err is a sentinel or the Handle/Render error.
	Err error
}

// Error formats the wrapped error with the command name prefix.
func (e *CommandError) Error() string {
	if e == nil {
		return "<nil command error>"
	}
	return fmt.Sprintf("command %q: %v", e.Name, e.Err)
}

// Unwrap exposes the underlying cause for [errors.Is] / [errors.As].
func (e *CommandError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// dispatchOpts holds the options of one [Registry.Dispatch] call.
type dispatchOpts struct {
	busy func() bool
}

// DispatchOption tunes one [Registry.Dispatch] call.
type DispatchOption func(*dispatchOpts)

// WithBusyCheck makes Dispatch refuse while busy reports true.
func WithBusyCheck(busy func() bool) DispatchOption {
	return func(o *dispatchOpts) {
		o.busy = busy
	}
}

// precedenceOrder ranks the kinds for cross-kind collisions; higher wins.
var precedenceOrder = map[SourceKind]int{
	SourceMCP:     1,
	SourcePlugin:  2,
	SourceGlobal:  3,
	SourceProject: 4,
	SourceBuiltin: 5,
}

// registryEntry is the registry's per-name slot.
type registryEntry struct {
	cmd     Command
	canon   string // canonical name (matches Definition.Name, lowercased)
	kind    SourceKind
	aliases []string // canonical aliases owned by this entry
}

// Registry is the dispatch table for slash commands.
type Registry struct {
	mu       sync.RWMutex
	commands map[string]*registryEntry // canonical name -> entry
	aliases  map[string]string         // alias -> canonical name
	optional map[string]string         // optional alias -> canonical name; consulted last
}

// NewRegistry returns an empty Registry ready for [Register] calls.
func NewRegistry() *Registry {
	return &Registry{
		commands: make(map[string]*registryEntry),
		aliases:  make(map[string]string),
		optional: make(map[string]string),
	}
}

// Register adds c under its name and aliases.
func (r *Registry) Register(c Command) error {
	if c == nil {
		return errors.New("command: nil registration")
	}
	def := c.Definition()
	canon := strings.ToLower(def.Name)
	if !ValidName(canon) {
		return fmt.Errorf("command: invalid name %q", def.Name)
	}
	for _, a := range def.Aliases {
		if !ValidName(strings.ToLower(a)) {
			return fmt.Errorf("command %q: invalid alias %q", canon, a)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	// Resolves precedence against any existing entry; nothing changes yet.
	var replacing *registryEntry
	if existing, ok := r.commands[canon]; ok {
		if existing.kind == def.Source.Kind {
			return &CommandError{Name: canon, Err: ErrCollision}
		}
		if existing.kind == SourceBuiltin {
			return &CommandError{Name: canon, Err: ErrReserved}
		}
		newRank := precedenceOrder[def.Source.Kind]
		oldRank := precedenceOrder[existing.kind]
		if newRank <= oldRank {
			// A registration ranked no higher is ignored without error.
			return nil
		}
		replacing = existing
	}
	// A name that is another command's alias is rejected.
	if owner, exists := r.aliases[canon]; exists && owner != canon {
		return fmt.Errorf("command %q: name collides with alias on %q", canon, owner)
	}

	canonAliases := make([]string, 0, len(def.Aliases))
	for _, a := range def.Aliases {
		ca := strings.ToLower(a)
		if ca == canon {
			continue // alias matches canonical — silently dedupe
		}
		// Aliases may not match another command's name or alias.
		if _, exists := r.commands[ca]; exists {
			return fmt.Errorf("command %q: alias %q collides with existing command", canon, a)
		}
		if owner, exists := r.aliases[ca]; exists && owner != canon {
			return fmt.Errorf("command %q: alias %q collides with alias on %q", canon, a, owner)
		}
		canonAliases = append(canonAliases, ca)
	}

	// All validation passed. Safe to mutate now.
	if replacing != nil {
		for _, a := range replacing.aliases {
			delete(r.aliases, a)
		}
		delete(r.commands, canon)
		maps.DeleteFunc(r.optional, func(_, owner string) bool { return owner == canon })
	}

	entry := &registryEntry{
		cmd:     c,
		canon:   canon,
		kind:    def.Source.Kind,
		aliases: canonAliases,
	}
	r.commands[canon] = entry
	for _, a := range canonAliases {
		r.aliases[a] = canon
	}
	// Optional aliases resolve last; the first claimant keeps each.
	for _, a := range def.OptionalAliases {
		oa := strings.ToLower(a)
		if _, taken := r.optional[oa]; !taken && ValidName(oa) {
			r.optional[oa] = canon
		}
	}
	return nil
}

// RegisterAll registers cmds, builtins first.
func (r *Registry) RegisterAll(cmds ...Command) (skipped []error, err error) {
	var loaded []Command
	for _, c := range cmds {
		if c != nil && c.Definition().Source.Kind != SourceBuiltin {
			loaded = append(loaded, c)
			continue
		}
		if err := r.Register(c); err != nil {
			return nil, err
		}
	}
	for _, c := range loaded {
		if err := r.Register(c); err != nil {
			skipped = append(skipped, fmt.Errorf("%s not loaded: %w", c.Definition().Source.Path, err))
		}
	}
	return skipped, nil
}

// lookup resolves a name or alias, ignoring case.
func (r *Registry) lookup(name string) (Command, bool) {
	key := strings.ToLower(name)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if entry, ok := r.commands[key]; ok {
		return entry.cmd, true
	}
	if canon, ok := r.aliases[key]; ok {
		if entry, ok := r.commands[canon]; ok {
			return entry.cmd, true
		}
	}
	if entry, ok := r.commands[r.optional[key]]; ok {
		return entry.cmd, true
	}
	return nil, false
}

// List returns all registered commands sorted by canonical name.
func (r *Registry) List() []Command {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.commands))
	for name := range r.commands {
		names = append(names, name)
	}
	slices.Sort(names)
	out := make([]Command, 0, len(names))
	for _, name := range names {
		out = append(out, r.commands[name].cmd)
	}
	return out
}

// Dispatch runs input as a slash command.
func (r *Registry) Dispatch(
	ctx context.Context, sess Session, input string, opts ...DispatchOption,
) (matched bool, err error) {
	name, args, ok := parseSlash(input)
	if !ok {
		return false, nil
	}

	o := &dispatchOpts{}
	for _, opt := range opts {
		opt(o)
	}

	cmd, found := r.lookup(name)
	if !found {
		// An unknown command's error carries the name as typed.
		return true, &CommandError{Name: name, Err: ErrUnknownCommand}
	}

	// Later errors carry the canonical name, not the alias.
	canon := strings.ToLower(cmd.Definition().Name)

	if o.busy != nil && o.busy() {
		return true, &CommandError{Name: canon, Err: ErrTurnInFlight}
	}

	switch c := cmd.(type) {
	case HandlerCommand:
		if hErr := c.Handle(ctx, sess, args); hErr != nil {
			return true, &CommandError{Name: canon, Err: hErr}
		}
		return true, nil
	case PromptCommand:
		rendered, rErr := c.Render(args)
		if rErr != nil {
			return true, &CommandError{Name: canon, Err: rErr}
		}
		if sErr := sess.SubmitPrompt(ctx, rendered); sErr != nil {
			return true, &CommandError{Name: canon, Err: sErr}
		}
		return true, nil
	default:
		return true, &CommandError{Name: canon, Err: ErrInvalidCommandShape}
	}
}
