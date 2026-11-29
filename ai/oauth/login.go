package oauth

import (
	"context"
	"errors"
	"fmt"
)

// Login signs in to provider with its flow (the browser for OpenAI, a
// device code for Copilot) and keeps the token in store. Beside
// llmconfig's token-source switch, this is the one place a provider adds.
func Login(ctx context.Context, store *Store, provider ProviderID, callbacks *FlowCallbacks) error {
	switch provider {
	case ProviderOpenAI:
		return OpenAIBrowserFlow(ctx, store, callbacks)
	case ProviderCopilot:
		if callbacks == nil || callbacks.OnDeviceCode == nil {
			return errors.New("oauth: a Copilot sign-in needs FlowCallbacks.OnDeviceCode to show its code")
		}
		dc, err := RequestCopilotDeviceCode(ctx)
		if err != nil {
			return err
		}
		callbacks.OnDeviceCode(dc)
		if err := CompleteCopilotDeviceFlow(ctx, store, dc); err != nil {
			return err
		}
		if callbacks.OnSuccess != nil {
			callbacks.OnSuccess(ProviderCopilot)
		}
		return nil
	default:
		return fmt.Errorf("oauth: unknown provider %q", provider)
	}
}
