package kit

import "github.com/latebit-io/nib/kit/dyncontext"

// ShellBinder is a [Tool] that may run shell itself.
type ShellBinder interface {
	// BindShell returns a copy whose shell runs via r.
	BindShell(r dyncontext.Runner) Tool
}

// BindToolShell rebinds t's shell to r for a [ShellBinder].
func BindToolShell(t Tool, r dyncontext.Runner) Tool {
	if b, ok := t.(ShellBinder); ok {
		return b.BindShell(r)
	}
	return t
}
