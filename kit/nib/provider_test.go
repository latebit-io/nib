package nib

import (
	"context"
	"strings"
	"testing"

	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/ai/oauth"
)

// isolateConfig keeps the person's llm.json, tokens, keys and key
// variables out of a test.
func isolateConfig(t *testing.T) {
	t.Helper()
	isolateHome(t)
	for _, k := range []string{llmconfig.DefaultKeyEnv, "LLM_BASE_URL", "LLM_MODEL", "LLM_EFFORT", "ANTHROPIC_API_KEY"} {
		t.Setenv(k, "")
	}
}

// TestLogin_Refuses: only a profile that signs in with OAuth can log in;
// nothing is started for the others.
func TestLogin_Refuses(t *testing.T) {
	isolateConfig(t)
	dir := t.TempDir()
	for profile, want := range map[string]string{
		"nope":      "profiles: anthropic",
		"anthropic": "set ANTHROPIC_API_KEY",
	} {
		err := Login(context.Background(), dir, profile, LoginOptions{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Login(%s) = %v, want it to say %q", profile, err, want)
		}
	}
	// A profile a session would refuse is refused before the sign-in.
	t.Setenv("LLM_EFFORT", "hihg")
	if err := Login(context.Background(), dir, "chatgpt", LoginOptions{}); err == nil || !strings.Contains(err.Error(), "unknown effort") {
		t.Errorf("Login(chatgpt) with a bad effort = %v, want it refused", err)
	}
}

// TestResolveProvider_SavedKey: a key saved for the active profile is
// used when the environment has none.
func TestResolveProvider_SavedKey(t *testing.T) {
	isolateConfig(t)
	write(t, llmconfig.GlobalConfigPath(), `{"active":"anthropic"}`)
	path, err := oauth.DefaultKeyStorePath()
	if err != nil {
		t.Fatal(err)
	}
	keys, err := oauth.NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if r, err := ResolveProvider(dir); err != nil || r.HasProvider() {
		t.Fatalf("before a key is saved: err %v, has provider %v; want neither", err, r.HasProvider())
	}
	if err := keys.Put("anthropic", "sk-test"); err != nil {
		t.Fatal(err)
	}
	r, err := ResolveProvider(dir)
	if err != nil || !r.HasProvider() {
		t.Errorf("with a saved key: err %v, has provider %v; want the key used", err, r.HasProvider())
	}
}
