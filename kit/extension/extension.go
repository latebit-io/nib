// Package extension defines bundles that specialize a base agent.
package extension

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/editor"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/presence"
	"github.com/latebit-io/nib/kit/toolperm"
)

// Extension is one switched-on unit of a session.
type Extension struct {
	// Toolset is its tools, hooks and slash commands.
	Toolset kit.Toolset
	// Prompt is added to the system prompt. Empty adds nothing.
	Prompt string
	// Reporter, when set, receives the session agent's status.
	Reporter presence.Reporter
	// Close releases what the extension holds.
	Close func() error
}

// Env is what a session gives a factory.
type Env struct {
	// Dir is the session's working directory.
	Dir string
	// Root is the project root Dir belongs to.
	Root string
	// Permission is the session's gate.
	Permission *permission.Gate
	// Editor, when set, has the project's files open.
	Editor editor.Files
	// ServerLists are language-server files that trusted plugins bring.
	ServerLists []string
}

// Factory builds an extension for one session.
type Factory func(ctx context.Context, env Env) (Extension, error)

// Spec is a compiled extension a binary offers.
type Spec struct {
	// Name is what configuration, flags and commands call it.
	Name string
	// Description is shown when extensions are listed.
	Description string
	// Default switches the extension on unless switched off.
	Default bool
	// New builds it for a session.
	New Factory
}

// Registry is the set of compiled extensions a binary offers.
type Registry struct {
	specs []Spec
}

// NewRegistry returns a registry of specs, in order.
func NewRegistry(specs ...Spec) (*Registry, error) {
	seen := map[string]bool{}
	for _, s := range specs {
		if s.Name == "" || s.New == nil {
			return nil, fmt.Errorf("extension: spec %q needs a name and a factory", s.Name)
		}
		if seen[s.Name] {
			return nil, fmt.Errorf("extension: %q is registered twice", s.Name)
		}
		seen[s.Name] = true
	}
	return &Registry{specs: slices.Clone(specs)}, nil
}

// Specs returns every registered extension, in registration order.
func (r *Registry) Specs() []Spec {
	if r == nil {
		return nil
	}
	return slices.Clone(r.specs)
}

// Select returns the extensions a session runs under s.
func (r *Registry) Select(s Switches) ([]Spec, error) {
	specs := r.Specs()
	var errs []error
	for _, name := range slices.Concat(s.Enable, s.Disable) {
		if !slices.ContainsFunc(specs, func(spec Spec) bool { return spec.Name == name }) {
			errs = append(errs, fmt.Errorf("extension: unknown extension %q", name))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	var on []Spec
	for _, spec := range specs {
		if (spec.Default || slices.Contains(s.Enable, spec.Name)) && !slices.Contains(s.Disable, spec.Name) {
			on = append(on, spec)
		}
	}
	return on, nil
}

// Restrict returns e with only the tools m allows.
func Restrict(e Extension, m *toolperm.Matcher) Extension {
	if m == nil {
		return e
	}
	e.Toolset.Tools = slices.DeleteFunc(slices.Clone(e.Toolset.Tools), func(t kit.Tool) bool {
		return !m.Admits(t.Definition().Function.Name)
	})
	return e
}
