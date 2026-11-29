package oauth

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestLogin_Refuses: an unknown provider, or a device flow with nowhere
// to show its code, fails before anything is requested.
func TestLogin_Refuses(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	for provider, want := range map[ProviderID]string{"nope": "unknown provider", ProviderCopilot: "OnDeviceCode"} {
		if err := Login(context.Background(), store, provider, &FlowCallbacks{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Login(%s) = %v, want it to say %q", provider, err, want)
		}
	}
}
