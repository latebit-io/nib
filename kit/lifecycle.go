package kit

// AgentLifecycle is what a frontend needs to release an agent's
// goroutines and channels when it exits. [*Agent] satisfies it.
type AgentLifecycle interface {
	// Close releases the resources the agent holds. After Close
	// returns, no further events will be emitted on the agent's
	// event channel and no further runs may be started. Idempotent;
	// safe to call more than once.
	Close()
}

// Compile-time assertion that [*Agent] satisfies [AgentLifecycle].
// Kept next to the interface so a Close-signature change fails the
// build at the contract definition.
var _ AgentLifecycle = (*Agent)(nil)
