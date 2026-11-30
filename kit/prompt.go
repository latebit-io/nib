package kit

// PromptContributor is the optional interface a [Tool] implements to
// add usage guidance to a system prompt: what its schema cannot teach.
// The loop never reads it; a host collects it with [ToolPromptGuidelines].
type PromptContributor interface {
	// PromptGuidelines returns guidance bullets for the system prompt.
	// Each entry is one bullet: a single sentence or two, no leading
	// dash, no trailing newline. The returned slice must be stable
	// across calls. A tool whose guidance depends on registration-time
	// wiring may compute the slice at construction; it must not vary
	// per invocation.
	PromptGuidelines() []string
}

// ToolPromptGuidelines returns t's prompt guidance bullets, or nil when
// the concrete type does not implement [PromptContributor]. Consumers
// building a system prompt call this per registered tool, preserving
// registration order so the rendered section is stable across runs.
func ToolPromptGuidelines(t Tool) []string {
	if p, ok := t.(PromptContributor); ok {
		return p.PromptGuidelines()
	}
	return nil
}
