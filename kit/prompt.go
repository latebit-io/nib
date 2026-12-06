package kit

// PromptContributor is a [Tool] that adds system prompt guidance.
type PromptContributor interface {
	// PromptGuidelines returns guidance bullets for the system prompt.
	PromptGuidelines() []string
}

// ToolPromptGuidelines returns t's guidance bullets; nil without [PromptContributor].
func ToolPromptGuidelines(t Tool) []string {
	if p, ok := t.(PromptContributor); ok {
		return p.PromptGuidelines()
	}
	return nil
}
