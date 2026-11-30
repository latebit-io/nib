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

// ErrUnknownCommand is the sentinel returned (wrapped in
// [CommandError]) when input parses as a slash command but no
// matching name is registered.
var ErrUnknownCommand = errors.New("unknown command")

// ErrTurnInFlight is the sentinel returned (wrapped in
// [CommandError]) when [Registry.Dispatch] is called with a
// [WithBusyCheck] option whose probe reports an in-flight agent
// turn. Phase 1 dispatches between turns only; mid-stream
// dispatch is a future capability.
var ErrTurnInFlight = errors.New("turn in flight")

// ErrInvalidCommandShape is the sentinel returned (wrapped in
// [CommandError]) when a registered Command implements neither
// [HandlerCommand] nor [PromptCommand]. Adding a new shape (e.g.
// a streaming command) requires extending [Registry.Dispatch];
// this sentinel guards against silent misregistration.
var ErrInvalidCommandShape = errors.New("invalid command shape")

// ErrCollision is the sentinel returned by [Registry.Register]
// when a command is registered with the same name and source kind
// as an existing entry. Cross-kind shadowing is silent; same-kind
// collision is a programmer error.
var ErrCollision = errors.New("registration collision")

// ErrReserved is returned (wrapped in [CommandError]) when a command
// from a file or server takes a built-in command's name: a repository
// must not change what the binary's own commands do.
var ErrReserved = errors.New("name held by a built-in command")

// CommandError wraps a sentinel or handler error with the command
// name that produced it. Frontends use [errors.Is] against the
// sentinels above to render appropriately.
type CommandError struct {
	// Name is the canonical command name (lowercase, no slash). For
	// unknown commands it is the name the user typed; for handler
	// errors it is the registered command's canonical name.
	Name string

	// Err is the underlying cause — a sentinel from this package or
	// an error returned by the command's Handle/Render method.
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

// dispatchOpts carries the optional behavior flags for one
// [Registry.Dispatch] call. Constructed only inside Dispatch.
type dispatchOpts struct {
	busy func() bool
}

// DispatchOption tunes one [Registry.Dispatch] call. Use
// [WithBusyCheck] to refuse handler dispatch while the agent has a
// turn in flight.
type DispatchOption func(*dispatchOpts)

// WithBusyCheck installs a probe that returns true when an agent
// turn is in flight. Dispatch returns [ErrTurnInFlight] (wrapped
// in [CommandError]) when busy reports true. The probe is called
// once per Dispatch, before lookup runs the command.
//
// PromptCommand dispatch routes through SubmitPrompt and is
// safe to call between turns by definition; the busy check still
// applies because submitting a prompt while a turn is in flight
// would race the agent's input handling.
func WithBusyCheck(busy func() bool) DispatchOption {
	return func(o *dispatchOpts) {
		o.busy = busy
	}
}

// precedenceOrder ranks the kinds for cross-kind collisions: higher
// wins. Builtins top it (taking one's name is [ErrReserved]); then the
// person's own markdown, project over global, then plugin, then MCP.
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

// Registry is the dispatch table for slash commands. Safe for concurrent
// List and Dispatch; Register serializes against itself. The zero value
// is unusable: construct with [NewRegistry].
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

// Register adds c. A higher-ranked kind replaces a lower one and a
// lower one is ignored, except over a builtin ([ErrReserved]); the same
// kind, an invalid name or a clashing alias is an error. No command is removed.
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

	// Resolve precedence against any existing entry, but do not mutate
	// the registry yet — alias validation below must run while every
	// invariant still holds, so a validation failure cannot leave the
	// registry in a partial state.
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
			// Shadowed by an equal-or-higher precedence registration
			// already present — silently ignore. Returning nil here
			// matches the precedence model (cross-kind collisions are
			// not errors).
			return nil
		}
		replacing = existing
	}
	// Symmetric with the alias checks below: a canonical name that is
	// already some other command's alias would silently shadow that
	// alias in lookup (canonical names win), so reject it.
	if owner, exists := r.aliases[canon]; exists && owner != canon {
		return fmt.Errorf("command %q: name collides with alias on %q", canon, owner)
	}

	canonAliases := make([]string, 0, len(def.Aliases))
	for _, a := range def.Aliases {
		ca := strings.ToLower(a)
		if ca == canon {
			continue // alias matches canonical — silently dedupe
		}
		// An alias must not collide with another command's canonical
		// name or with another alias. Aliases owned by the entry
		// being replaced (owner == canon) are not collisions —
		// they're about to be released.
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
	// Kept apart and looked up last, so any command or alias, earlier or
	// later, has the name first; among optional ones the first keeps it.
	for _, a := range def.OptionalAliases {
		oa := strings.ToLower(a)
		if _, taken := r.optional[oa]; !taken && ValidName(oa) {
			r.optional[oa] = canon
		}
	}
	return nil
}

// RegisterAll registers cmds, builtins first: a builtin's clash is the
// binary's bug and ends it with err. A file or server command that
// fails is returned in skipped, and the others still register.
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

// lookup resolves a name (or alias) to its registered command.
// Match is case-insensitive on the lookup key; the returned
// command's canonical name is whatever it registered under.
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
// The snapshot is taken under a single RLock so a concurrent
// [Register] cannot interleave between name collection and command
// resolution. Stable output makes /help deterministic.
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

// Dispatch parses input as a slash command and runs it through the
// registered handler.
//
// Return contract:
//   - matched=false, err=nil: input is not a slash command. Caller
//     forwards the original input to the agent unchanged.
//   - matched=true, err=nil: command ran successfully. Caller
//     swallows the input.
//   - matched=true, err non-nil: command was matched but failed.
//     err is always a [*CommandError]; use [errors.Is] against the
//     sentinels ([ErrUnknownCommand], [ErrTurnInFlight],
//     [ErrInvalidCommandShape]) or unwrap to inspect the cause.
//     Caller surfaces the error to the user.
//
// Dispatch is safe for concurrent calls. Handlers must themselves
// be safe for concurrent invocation if the frontend can dispatch
// in parallel — Phase 1 frontends serialize input handling, so
// per-call mutual exclusion is the frontend's responsibility, not
// the registry's.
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
		// Per CommandError doc: for unknown commands, Name is the name
		// the user typed (which is what we have — there is no canonical
		// to substitute).
		return true, &CommandError{Name: name, Err: ErrUnknownCommand}
	}

	// Post-lookup, every error must carry the canonical name per the
	// CommandError contract. The user may have typed an alias; resolve
	// it to canonical once and reuse for all subsequent errors.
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
