package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/ai/llmtest"
	"github.com/latebit-io/nib/ai/oauth"
	"github.com/latebit-io/nib/kit/acp"
	"github.com/latebit-io/nib/kit/nib"
)

// noKeys hides the person's config and every provider key.
func noKeys(t *testing.T) {
	t.Helper()
	isolate(t)
	for _, k := range []string{
		brand.EnvConfigDir, "LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL", "LLM_EFFORT", "ANTHROPIC_API_KEY",
		"OPENAI_API_KEY", "GEMINI_API_KEY", "OPENROUTER_API_KEY", "MINIMAX_API_KEY", "SAKANA_API_KEY",
	} {
		t.Setenv(k, "")
	}
}

// TestModelCommand checks /model lists, switches and saves, and /login's answers.
func TestModelCommand(t *testing.T) {
	noKeys(t)
	t.Setenv("GEMINI_API_KEY", "g")
	t.Setenv("OPENROUTER_API_KEY", "o")
	t.Setenv("WORK_TEST_KEY", "w")
	root := t.TempDir()
	project := `{"profiles":{"work":{"base_url":"https://example.test/v1","model":"w1","api_key_env":"WORK_TEST_KEY"}}}`
	if err := os.MkdirAll(filepath.Join(root, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".project", "llm.json"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	resolved, err := nib.UseProfile(root, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	s, err := newSession(t.Context(), root, "base", resolved, llmtest.NewScripted(), choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close("other") })
	tm := open(t, s, false)

	tm.say("/model", "Switch with /model")
	for _, want := range []string{
		"Model: gemini-3.8-flash on gemini.", "* gemini", "openrouter  google/gemini-3.8-flash  ready",
		"needs a key: nib login anthropic in a terminal", "sign in: /login chatgpt",
	} {
		if !strings.Contains(tm.out.String(), want) {
			t.Errorf("/model never showed %q in:\n%s", want, tm.out.String())
		}
	}
	tm.say("/model openrouter", "Model is now google/gemini-3.8-flash on openrouter. The conversation continues. Later sessions start with it.")
	tm.say("/model my-model", "Model is now my-model on openrouter.")
	cfg, _ := llmconfig.Resolve(root)
	if cfg.Active != "openrouter" || cfg.Profiles["openrouter"].Model != "my-model" || s.resolved.Profile != "openrouter" {
		t.Errorf("saved active %q with model %q, session on %q; want openrouter and my-model", cfg.Active, cfg.Profiles["openrouter"].Model, s.resolved.Profile)
	}
	tm.say("/model anthropic", "anthropic cannot run yet: nib login anthropic in a terminal")
	tm.say("/model gemini flash-x", "Model is now flash-x on gemini.")
	tm.say("/model a b c", "usage: /model")
	tm.say("/login anthropic", "takes an API key, which is not typed here")
	tm.say("/login nope", "no model profile is named")
	tm.say("/login openrouter", "on openrouter.")
	tm.say("/login", "Switch with /model")
	// A near miss of a profile name is refused.
	tm.say("/model geminy", "did you mean gemini? A model is set with /model openrouter geminy")
	tm.say("/login none", `"none" is not a name a profile can be set up under`)
	tm.say("/model mini", "Model is now mini on openrouter.")
	// Another letter case of a profile's name is refused too.
	tm.say("/model GEMINI", `no profile is named "GEMINI": did you mean gemini`)
	tm.say("/model env my-model", `"env" is not a profile to switch to`)
	// LLM_MODEL also sets the model of a picked profile.
	t.Setenv("LLM_MODEL", "env-model")
	tm.say("/model gemini", "Model is now env-model on gemini. The conversation continues. Later sessions start with it.")
	// The answer says when the environment overrides what was saved.
	const overridden = "It is saved, but the environment or this project's llm.json sets what sessions here start with."
	tm.say("/model gemini flash-y", "Model is now flash-y on gemini. The conversation continues. "+overridden)
	t.Setenv("LLM_MODEL", "")
	tm.say("/model openrouter", "Later sessions start with it.")
	// A project's own profile is not saved globally.
	tm.say("/model work", "Model is now w1 on work. The conversation continues. It is this project's profile, so the choice is not saved.")
	if cfg, _ := llmconfig.Resolve(""); cfg.Active != "openrouter" {
		t.Errorf("after choosing the project's profile the saved one is %q; want openrouter still", cfg.Active)
	}
	// The starred row shows the running model, saved or not.
	tm.say("/model work w9", "Model is now w9 on work.")
	tm.say("/model", "Model: w9 on work.")
	rows := strings.Split(tm.out.String(), "\n")
	if i := slices.IndexFunc(rows, func(row string) bool { return strings.HasPrefix(row, "* work") && strings.Contains(row, "w9") }); i < 0 {
		t.Errorf("the starred row never showed w9 in:\n%s", tm.out.String())
	}
	// A project choosing its own profile overrides the saved one.
	chosen := strings.Replace(project, `{"profiles"`, `{"active":"work","profiles"`, 1)
	if err := os.WriteFile(filepath.Join(root, ".project", "llm.json"), []byte(chosen), 0o644); err != nil {
		t.Fatal(err)
	}
	tm.say("/model gemini", "Model is now flash-y on gemini. The conversation continues. "+overridden)
	tm.quit()
}

// TestNearest checks which words count as a mistyped profile name.
func TestNearest(t *testing.T) {
	names := []string{"anthropic", "fugu", "gamina", "gemini", "minimax", "ñandú", "openrouter"}
	for word, want := range map[string]string{
		"nandu":      "ñandú",
		"geminy":     "gemini",
		"antropic":   "anthropic",
		"GEMINI":     "gemini",
		"Fugu":       "fugu",
		"GEMINY":     "gemini",
		"opanrauter": "openrouter",
		"opanrautar": "",
		"fugo":       "",
		"mini":       "",
		"gemini-3":   "",
		"geminiab":   "",
		"gpt-5":      "",
		"gemini":     "",
		"fügü":       "",
		"gemïni":     "gemini",
	} {
		if got := nearest(word, names); got != want {
			t.Errorf("nearest(%q) = %q; want %q", word, got, want)
		}
	}
}

// TestModelSetting checks the editor's setting in each kind of session.
func TestModelSetting(t *testing.T) {
	noKeys(t)
	t.Setenv("GEMINI_API_KEY", "g")
	config := `{"profiles":{"bad":{"base_url":"https://bad.test/v1","model":"b1","api_key_env":"GEMINI_API_KEY","effort":"hihg"},
		"env":{"base_url":"https://e.test/v1","model":"e1","api_key_env":"GEMINI_API_KEY"},
		"none":{"base_url":"https://n.test/v1","model":"n1","api_key_env":"GEMINI_API_KEY"}}}`
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	// Profiles named env or none are not offered.
	for _, c := range (&session{root: root, resolved: &llmconfig.Resolved{Profile: "gemini"}, provider: llmtest.NewScripted()}).modelSetting().Choices {
		if c.Value == envProfile || c.Value == noModel {
			t.Errorf("the setting offers %+v; want profiles so named left out", c)
		}
	}
	gemini, err := nib.UseProfile(root, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	running := *gemini
	running.Model = "flash-x"
	described := func(opt acp.Option, value string) acp.Choice {
		i := slices.IndexFunc(opt.Choices, func(c acp.Choice) bool { return c.Value == value })
		if i < 0 {
			t.Fatalf("no choice %q in %+v", value, opt.Choices)
		}
		return opt.Choices[i]
	}

	// On a profile, the choice shows the model that runs.
	opt := (&session{root: root, resolved: &running, provider: llmtest.NewScripted()}).modelSetting()
	if opt.Current != "gemini" || described(opt, "gemini").Name != "gemini: flash-x" || opt.Choices[0].Value == envProfile {
		t.Errorf("on gemini: current %q, choices %+v; want gemini with the running model", opt.Current, opt.Choices)
	}
	if c := described(opt, "bad"); !strings.Contains(c.Description, "cannot run: ") || !strings.Contains(c.Description, "unknown effort") {
		t.Errorf("the profile with a bad effort is described %q; want the fault", c.Description)
	}
	if c := described(opt, "chatgpt"); c.Description != "sign in: /login chatgpt" {
		t.Errorf("chatgpt is described %q; want the sign-in", c.Description)
	}
	// Started from the environment, the session is its own choice.
	opt = (&session{root: root, resolved: &llmconfig.Resolved{Profile: envProfile, Model: "em"}, provider: llmtest.NewScripted()}).modelSetting()
	if opt.Current != envProfile || opt.Choices[0].Value != envProfile || opt.Choices[0].Name != "env: em" {
		t.Errorf("from the environment: current %q, first %+v; want the env choice", opt.Current, opt.Choices[0])
	}
	// Signed out, no model is the current choice.
	out := &session{root: root, resolved: &llmconfig.Resolved{Profile: "chatgpt", OAuthProvider: "openai"}, provider: noProvider{}}
	opt = out.modelSetting()
	if opt.Current != noModel || opt.Choices[0].Value != noModel || !strings.Contains(opt.Choices[0].Description, "/login chatgpt signs in") {
		t.Errorf("signed out: current %q, first %+v; want no model and the sign-in help", opt.Current, opt.Choices[0])
	}
}

// recorder is a server keeping the last Authorization it got.
type recorder struct {
	mu   sync.Mutex
	sent string
	*httptest.Server
}

// newRecorder starts a recorder that answers 400.
func newRecorder(t *testing.T) *recorder {
	r := &recorder{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.sent = req.Header.Get("Authorization")
		r.mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(r.Close)
	return r
}

// ask sends one message through p and returns the Authorization.
func (r *recorder) ask(t *testing.T, p llm.Provider) string {
	t.Helper()
	events, err := p.Stream(t.Context(), []llm.Message{{Role: "user", Content: "hi"}}, nil)
	if err == nil {
		for range events {
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sent
}

// TestProviderFor_FollowsTheSession checks subagents get a newer key.
func TestProviderFor_FollowsTheSession(t *testing.T) {
	noKeys(t)
	srv := newRecorder(t)
	cfg := &llmconfig.Config{Profiles: map[string]llmconfig.Profile{"loc": {BaseURL: srv.URL, Model: "m", APIKeyEnv: "LOC_TEST_KEY"}}}
	read := func(key string) *llmconfig.Resolved {
		t.Setenv("LOC_TEST_KEY", key)
		return llmconfig.ResolveNamed(cfg, "loc")
	}
	current := read("k1")
	build := providerFor(func() *llmconfig.Resolved { return current })
	sends := func() string {
		t.Helper()
		p, err := build("", "")
		if err != nil {
			t.Fatal(err)
		}
		return srv.ask(t, p)
	}
	if got := sends(); got != "Bearer k1" {
		t.Fatalf("a subagent sent %q; want the session's key", got)
	}
	// The session's profile is read again, as /login does.
	current = read("k2")
	if got := sends(); got != "Bearer k2" {
		t.Errorf("after the profile was read again a subagent sent %q; want the newer key", got)
	}
}

// TestCredentialHint checks what a start without credentials suggests.
func TestCredentialHint(t *testing.T) {
	noKeys(t)
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	loc := &llmconfig.Resolved{Profile: "loc", APIKeyEnv: "LOC_TEST_KEY"}
	if got := credentialHint(loc, root); !strings.Contains(got, "run nib login loc, or set LOC_TEST_KEY") || strings.Contains(got, "LLM_API_KEY") {
		t.Errorf("hint for a key profile = %q; want nib login and its variable", got)
	}
	t.Setenv("LLM_API_KEY", "shared")
	if got := credentialHint(loc, root); !strings.Contains(got, "LLM_API_KEY is set, but loc reads its key from LOC_TEST_KEY") {
		t.Errorf("hint with the shared key set = %q; want it to say the key is not used", got)
	}
	if got := credentialHint(&llmconfig.Resolved{Profile: envProfile, APIKeyEnv: "LLM_API_KEY"}, root); !strings.Contains(got, "set LLM_API_KEY or configure") {
		t.Errorf("hint with no profile chosen = %q; want the shared variable", got)
	}
	if got := credentialHint(&llmconfig.Resolved{Profile: "chatgpt", OAuthProvider: "openai"}, root); got != "run nib login chatgpt" {
		t.Errorf("hint for a sign-in profile = %q; want nib login", got)
	}
}

// TestSignedOut checks a session without credentials and its recovery.
func TestSignedOut(t *testing.T) {
	noKeys(t)
	root := t.TempDir()
	resolved, provider, err := startProvider(root)
	if _, out := provider.(noProvider); err != nil || !out {
		t.Fatalf("startProvider = %T, %v; want the stand-in provider", provider, err)
	}
	if _, err := provider.Stream(t.Context(), nil, nil); err == nil {
		t.Error("the stand-in provider answered a request")
	}
	s, err := newSession(t.Context(), root, "base", resolved, provider, choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close("other") })
	pass := func(_ context.Context, text string) (string, error) { return text, nil }
	if _, err := s.gate(pass)(t.Context(), "hi"); !s.signedOut() || err == nil || !strings.Contains(err.Error(), "No model is set up") {
		t.Errorf("a prompt without a model: %v; want it refused with the guidance", err)
	}
	// Another fault than missing credentials is shown as it is.
	t.Setenv("GEMINI_API_KEY", "g")
	t.Setenv("LLM_EFFORT", "hihg")
	if _, err := s.gate(pass)(t.Context(), "hi"); err == nil || !strings.Contains(err.Error(), "unknown effort") {
		t.Errorf("a prompt with a broken setting: %v; want that fault named", err)
	}
	// The next prompt picks up a key added later.
	t.Setenv("LLM_EFFORT", "")
	if text, err := s.gate(pass)(t.Context(), "hi"); err != nil || text != "hi" || s.signedOut() || s.resolved.Profile != "gemini" {
		t.Errorf("after a key appeared: %q, %v, on %q; want the prompt through on gemini", text, err, s.resolved.Profile)
	}
	// An editor's choice that is saved needs no note.
	t.Setenv("OPENROUTER_API_KEY", "o")
	var said []string
	s.say = func(text string) { said = append(said, text) }
	if err := s.chooseSetting(modelOption, "openrouter"); err != nil || s.resolved.Profile != "openrouter" || len(said) != 0 {
		t.Errorf("a saved choice: %v, on %q, said %q; want the switch made and nothing said", err, s.resolved.Profile, said)
	}
	// Choosing the current value changes nothing.
	running := s.resolved
	if err := s.chooseSetting(modelOption, "openrouter"); err != nil || s.resolved != running || len(said) != 0 {
		t.Errorf("the current value chosen again: %v, said %q; want nothing done", err, said)
	}
	// One that cannot be saved is said in the conversation.
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(`{broken`), 0o644); err != nil {
		t.Fatal(err)
	}
	err = s.chooseSetting(modelOption, "gemini")
	if err != nil || s.resolved.Profile != "gemini" || len(said) != 1 || !strings.Contains(said[0], "on gemini") || !strings.Contains(said[0], notSaved) {
		t.Errorf("an unsaved choice: %v, on %q, said %q; want the switch made and the fault said once", err, s.resolved.Profile, said)
	}
	for _, value := range []string{noModel, envProfile} {
		if err := s.chooseSetting(modelOption, value); err == nil {
			t.Errorf("choosing %q was accepted; want it refused", value)
		}
	}
	if err := s.chooseSetting("other", "x"); err == nil || !strings.Contains(err.Error(), "no setting is named") {
		t.Errorf("an unknown setting: %v; want it refused", err)
	}
}

// TestSignedOutHelp checks the guidance for each kind of profile.
func TestSignedOutHelp(t *testing.T) {
	noKeys(t)
	for want, r := range map[string]*llmconfig.Resolved{
		"Profile chatgpt is not signed in. /login chatgpt signs in": {Profile: "chatgpt", OAuthProvider: "openai"},
		"Profile loc has no API key. Run `nib login loc`":           {Profile: "loc", APIKeyEnv: "LOC_TEST_KEY"},
		"No model is set up. Type /model":                           {Profile: envProfile, APIKeyEnv: "LLM_API_KEY"},
	} {
		if got := (&session{resolved: r}).signedOutHelp(); !strings.HasPrefix(got, want) {
			t.Errorf("help for %s = %q; want it to start %q", r.Profile, got, want)
		}
	}
}

// TestACP_SignedOut checks an editor session without credentials.
func TestACP_SignedOut(t *testing.T) {
	noKeys(t)
	root := t.TempDir()
	cfg := acp.Config{Open: func(ctx context.Context, req acp.OpenRequest) (*acp.Session, error) {
		return openACP(ctx, req, choices{})
	}}
	fromEditor, toNib := io.Pipe()
	fromNib, toEditor := io.Pipe()
	served := make(chan error, 1)
	go func() { served <- acp.Serve(context.Background(), fromEditor, toEditor, cfg) }()
	e := &acpEditor{t: t, to: toNib, waiting: map[string]chan wire{}, written: map[string]string{}, buffers: map[string]string{}}
	go e.read(fromNib)

	type options struct {
		ConfigOptions []struct {
			ID           string
			Category     string
			CurrentValue string
		}
	}
	model := func(raw json.RawMessage) string {
		var res options
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
		for _, o := range res.ConfigOptions {
			if o.ID == modelOption && o.Category == "model" {
				return o.CurrentValue
			}
		}
		return "no model option"
	}
	e.call("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{}})
	opened := e.call("session/new", map[string]any{"cwd": root, "mcpServers": []any{}})
	var res struct{ SessionID string }
	if err := json.Unmarshal(opened.Result, &res); err != nil || opened.Error != nil || model(opened.Result) != noModel {
		t.Fatalf("session/new = %s, %+v, %v; want a session with no model chosen", opened.Result, opened.Error, err)
	}
	id := res.SessionID
	if got := e.prompt(id, "hello"); got != "end_turn" || !strings.Contains(e.seen(), "No model is set up") {
		t.Errorf("a prompt without a model = %s; want the guidance in:\n%s", got, e.seen())
	}
	e.prompt(id, "/model")
	if seen := e.seen(); !strings.Contains(seen, "sign in: /login chatgpt") || !strings.Contains(seen, `"name":"login"`) {
		t.Errorf("/model and the /login command are missing from:\n%s", seen)
	}

	t.Setenv("GEMINI_API_KEY", "g")
	choose := func(value string) wire {
		return e.call("session/set_config_option", map[string]string{"sessionId": id, "configId": modelOption, "value": value})
	}
	if m := choose("gemini"); m.Error != nil || model(m.Result) != "gemini" {
		t.Errorf("choosing gemini: %s, %+v; want it chosen", m.Result, m.Error)
	}
	if m := choose("anthropic"); m.Error == nil || !strings.Contains(m.Error.Message, "cannot run yet") {
		t.Errorf("choosing a profile without a key: %+v; want it refused", m.Error)
	}

	if err := toNib.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-served; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

// TestACP_SignInOffered checks when an editor is asked to sign in.
func TestACP_SignInOffered(t *testing.T) {
	noKeys(t)
	cfg := acp.Config{
		AuthMethods: []acp.AuthMethod{{ID: "login", Name: "Sign in", Type: acp.AuthTerminal, Args: []string{"login", "chatgpt"}}},
		Open: func(ctx context.Context, req acp.OpenRequest) (*acp.Session, error) {
			return openACP(ctx, req, choices{})
		},
	}
	fromEditor, toNib := io.Pipe()
	fromNib, toEditor := io.Pipe()
	served := make(chan error, 1)
	go func() { served <- acp.Serve(context.Background(), fromEditor, toEditor, cfg) }()
	e := &acpEditor{t: t, to: toNib, waiting: map[string]chan wire{}, written: map[string]string{}, buffers: map[string]string{}}
	go e.read(fromNib)
	e.call("initialize", map[string]any{"protocolVersion": 1, "clientCapabilities": map[string]any{"auth": map[string]any{"terminal": true}}})

	// With no profile chosen, a sign-in can start one.
	opened := e.call("session/new", map[string]any{"cwd": t.TempDir(), "mcpServers": []any{}})
	if opened.Error == nil || opened.Error.Code != acp.CodeAuthRequired {
		t.Errorf("no profile chosen: %s, %+v; want auth required", opened.Result, opened.Error)
	}
	// A chosen key profile takes no sign-in: the session opens.
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(`{"active":"anthropic"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	opened = e.call("session/new", map[string]any{"cwd": t.TempDir(), "mcpServers": []any{}})
	if opened.Error != nil || !strings.Contains(string(opened.Result), `"currentValue":"`+noModel+`"`) {
		t.Errorf("a key profile without its key: %s, %+v; want a signed-out session", opened.Result, opened.Error)
	}
	// A chosen sign-in profile is one the editor can use.
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(`{"active":"chatgpt"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	opened = e.call("session/new", map[string]any{"cwd": t.TempDir(), "mcpServers": []any{}})
	if opened.Error == nil || opened.Error.Code != acp.CodeAuthRequired {
		t.Errorf("a sign-in profile not signed in: %s, %+v; want auth required", opened.Result, opened.Error)
	}

	if err := toNib.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-served; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

// TestSaveChoice checks what the answer says about later sessions.
func TestSaveChoice(t *testing.T) {
	noKeys(t)
	t.Setenv("A_TEST_KEY", "a")
	t.Setenv("B_TEST_KEY", "b")
	global := `{"profiles":{"a":{"base_url":"https://a.test/v1","model":"m","api_key_env":"A_TEST_KEY"},"b":{"base_url":"https://b.test/v1","model":"m","api_key_env":"B_TEST_KEY"}}}`
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(global), 0o644); err != nil {
		t.Fatal(err)
	}
	plain, owned := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(owned, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(owned, ".project", "llm.json"), []byte(`{"active":"b"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := nib.UseProfile(plain, "a")
	if err != nil {
		t.Fatal(err)
	}
	if got := saveChoice(plain, a, ""); got != savedForLater {
		t.Errorf("a saved choice = %q; want %q", got, savedForLater)
	}
	// A project choosing another profile, same model, overrides it.
	if got := saveChoice(owned, a, ""); !strings.Contains(got, "this project's llm.json sets what sessions here start with") {
		t.Errorf("under a project's own choice = %q; want the override said", got)
	}
	if got := saveChoice(plain, &llmconfig.Resolved{Profile: envProfile, Model: "x"}, "x"); !strings.HasPrefix(got, "It is not saved") {
		t.Errorf("with no profile chosen = %q; want it said that nothing is saved", got)
	}
	// Credentials that went away since are said.
	t.Setenv("A_TEST_KEY", "")
	if got := saveChoice(plain, a, ""); !strings.Contains(got, "credentials are gone") {
		t.Errorf("after the key went away = %q; want that said", got)
	}
	keys, err := oauth.DefaultKeyStorePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keys, []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := saveChoice(plain, a, ""); !strings.Contains(got, "could not read its credentials") {
		t.Errorf("with an unreadable key store = %q; want that said", got)
	}
}

// TestLogin_Key checks nib login saves a piped key.
func TestLogin_Key(t *testing.T) {
	noKeys(t)
	root := t.TempDir()
	stdin := os.Stdin
	t.Cleanup(func() { os.Stdin = stdin })
	// login runs nib login with key on its standard input.
	login := func(profile, key string) error {
		t.Helper()
		in, out, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(out, key+"\n"); err != nil {
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
		os.Stdin = in
		return runLogin([]string{"--root", root, profile})
	}

	if err := login("openrouter", "sk-test"); err != nil {
		t.Fatal(err)
	}
	resolved, _, err := newProvider(root)
	cfg, _ := llmconfig.Resolve(root)
	if err != nil || resolved.Profile != "openrouter" || cfg.Active != "openrouter" {
		t.Errorf("after nib login openrouter: profile %v, active %q, %v; want openrouter ready and active", resolved, cfg.Active, err)
	}
	if err := runLogin([]string{"--root", root}); err != nil {
		t.Errorf("nib login without a profile: %v; want the list", err)
	}
	if err := runLogin([]string{"--root", root, "nope"}); err == nil || !strings.Contains(err.Error(), "no model profile is named") {
		t.Errorf("nib login nope: %v; want the profiles named", err)
	}
	// A broken setting is reported; the start-up profile stays.
	t.Setenv("LLM_EFFORT", "hihg")
	err = login("gemini", "sk-two")
	if cfg, _ := llmconfig.Resolve(root); err == nil || !strings.Contains(err.Error(), "unknown effort") || cfg.Active != "openrouter" {
		t.Errorf("nib login with a broken setting: %v, active %q; want the fault and openrouter kept", err, cfg.Active)
	}
}

// shown records what a command displays.
type shown struct{ lines []string }

// Display implements [command.Session].
func (s *shown) Display(text string) { s.lines = append(s.lines, text) }

// SubmitPrompt implements [command.Session]: commands here send nothing.
func (s *shown) SubmitPrompt(context.Context, string) error { return nil }

// TestLogin_ReadsTheProfileAgain checks /login picks up a newer key.
func TestLogin_ReadsTheProfileAgain(t *testing.T) {
	noKeys(t)
	srv := newRecorder(t)
	config := `{"active":"loc","profiles":{"loc":{"base_url":"` + srv.URL + `","model":"m","api_key_env":"LOC_TEST_KEY"}}}`
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOC_TEST_KEY", "")
	t.Setenv("LLM_API_KEY", "shared")
	root := t.TempDir()

	// Its own variable unset, the profile starts signed out.
	resolved, provider, err := startProvider(root)
	if err != nil || provider != (noProvider{}) {
		t.Fatalf("with only the shared key: %T, %v; want a signed-out start", provider, err)
	}
	s, err := newSession(t.Context(), root, "base", resolved, provider, choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close("other") })
	ask := func() string {
		t.Helper()
		return srv.ask(t, s.provider)
	}
	out := &shown{}
	if err := s.model(out, "loc"); err == nil || !strings.Contains(err.Error(), "loc cannot run yet") {
		t.Errorf("/model on the signed-out profile: %v; want it refused", err)
	}
	// Signed out, naming the profile reads its credentials again.
	if err := nib.SaveKey(root, "loc", "k1"); err != nil {
		t.Fatal(err)
	}
	if err := s.model(out, "loc"); err != nil || s.signedOut() || ask() != "Bearer k1" {
		t.Fatalf("/model on the profile once it has a key: %v, sent %q; want its saved key", err, ask())
	}
	if err := nib.SaveKey(root, "loc", "k2"); err != nil {
		t.Fatal(err)
	}
	if err := s.model(out, "loc"); err != nil || ask() != "Bearer k1" {
		t.Errorf("/model on the current profile: %v, sent %q; want its credentials kept", err, ask())
	}
	if len(out.lines) == 0 || !strings.Contains(out.lines[len(out.lines)-1], "Already on loc with model m") {
		t.Errorf("/model on the current profile showed %q; want it to say nothing changed", out.lines)
	}
	if err := (loginCommand{s}).Handle(t.Context(), out, "loc"); err != nil || ask() != "Bearer k2" {
		t.Errorf("/login on the current profile: %v, sent %q; want the newer key", err, ask())
	}
	// A setting the profile cannot run with is named.
	t.Setenv("LLM_EFFORT", "hihg")
	if err := s.model(out, "gemini"); err == nil || !strings.Contains(err.Error(), "unknown effort") {
		t.Errorf("/model with a bad effort: %v; want that fault", err)
	}
	t.Setenv("LLM_EFFORT", "")
	for _, word := range []string{envProfile, noModel} {
		if err := s.model(out, word); err == nil || !strings.Contains(err.Error(), "is not a profile") {
			t.Errorf("/model %s: %v; want it refused", word, err)
		}
	}
}

// TestSignedOutHelp_SharedKey checks the help names an unused LLM_API_KEY.
func TestSignedOutHelp_SharedKey(t *testing.T) {
	s := &session{resolved: &llmconfig.Resolved{Profile: "loc", APIKeyEnv: "LOC_TEST_KEY"}}
	t.Setenv(llmconfig.DefaultKeyEnv, "")
	if got := s.signedOutHelp(); strings.Contains(got, llmconfig.DefaultKeyEnv) {
		t.Errorf("without the shared key, the help is %q; want it left out", got)
	}
	t.Setenv(llmconfig.DefaultKeyEnv, "shared")
	if got := s.signedOutHelp(); !strings.Contains(got, "LLM_API_KEY is set, but loc reads its key from LOC_TEST_KEY") {
		t.Errorf("with the shared key set, the help is %q; want it to say the key is not used", got)
	}
}

// TestLogin_ReservedName checks nib login refuses env and none.
func TestLogin_ReservedName(t *testing.T) {
	noKeys(t)
	config := `{"profiles":{"env":{"base_url":"https://envnamed.test/v1","api_key_env":"ENVNAMED_TEST_KEY"},
		"none":{"base_url":"https://nonenamed.test/v1","api_key_env":"NONENAMED_TEST_KEY"}}}`
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	t.Cleanup(func() { os.Stdin = stdin })
	in, out, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(out, "secret\n"); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdin = in
	root := t.TempDir()
	for _, name := range []string{envProfile, noModel} {
		if err := runLogin([]string{"--root", root, name}); err == nil || !strings.Contains(err.Error(), "is not a name a profile can be set up under") {
			t.Errorf("nib login %s: %v; want it refused", name, err)
		}
	}
	left, err := io.ReadAll(in)
	if err != nil || string(left) != "secret\n" {
		t.Errorf("after the refusals the input holds %q, %v; want the key unread", left, err)
	}
	cfg, _ := llmconfig.Resolve(root)
	if r, err := nib.ResolveProvider(root); err != nil || r.HasProvider() || cfg.Active != "" {
		t.Errorf("after the refusals: provider %v, active %q, %v; want none chosen", r.HasProvider(), cfg.Active, err)
	}
}

// printed runs fn and returns what it printed.
func printed(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	stdout := os.Stdout
	defer func() { os.Stdout = stdout }()
	in, out, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = out
	text := make(chan string, 1)
	go func() {
		data, err := io.ReadAll(in)
		if err := errors.Join(err, in.Close()); err != nil {
			t.Errorf("read what was printed: %v", err)
		}
		text <- string(data)
	}()
	result := fn()
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return <-text, result
}

// TestLogin_List checks what nib login prints about the start.
func TestLogin_List(t *testing.T) {
	noKeys(t)
	root := t.TempDir()
	list := func() string {
		t.Helper()
		text, err := printed(t, func() error { return runLogin([]string{"--root", root}) })
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	config := func(body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// From the LLM_ variables alone, no profile is starred.
	t.Setenv("LLM_API_KEY", "shared")
	if got := list(); strings.Contains(got, "* ") || !strings.Contains(got, "Sessions start with google/gemini-3.8-flash from the environment's LLM_ variables.") {
		t.Errorf("from the environment the list is:\n%s\nwant no star and the start said", got)
	}
	// A chosen profile is starred, with or without its key.
	config(`{"active":"gemini"}`)
	if got := list(); !strings.Contains(got, "* gemini") || strings.Contains(got, "Sessions start with") {
		t.Errorf("with gemini chosen the list is:\n%s\nwant it starred", got)
	}
	// A choice that names no profile is said.
	config(`{"active":"ghost"}`)
	if got := list(); !strings.Contains(got, `chooses the profile "ghost", which does not exist`) {
		t.Errorf("with a missing profile chosen the list is:\n%s\nwant that said", got)
	}

	// Setting up a second profile leaves a working start alone.
	t.Setenv("LLM_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "o")
	t.Setenv("GEMINI_API_KEY", "g")
	config(`{"active":"openrouter"}`)
	gemini, err := nib.UseProfile(root, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	text, err := printed(t, func() error { return activate(root, gemini) })
	cfg, _ := llmconfig.Resolve(root)
	if err != nil || !strings.Contains(text, "Sessions still start on openrouter; switch in a session with /model gemini.") || cfg.Active != "openrouter" {
		t.Errorf("activate(gemini) printed %q, %v, active %q; want openrouter kept and said", text, err, cfg.Active)
	}
	// The session's own list names a missing choice too.
	config(`{"active":"ghost"}`)
	out := &shown{}
	s := &session{root: root, resolved: gemini, provider: llmtest.NewScripted()}
	if err := s.listModels(out); err != nil || len(out.lines) != 1 || !strings.Contains(out.lines[0], `"ghost", which does not exist`) {
		t.Errorf("/model with a missing profile chosen: %v, %q; want that said", err, out.lines)
	}
}

// TestReservedNames checks env and none are set up nowhere.
func TestReservedNames(t *testing.T) {
	noKeys(t)
	t.Setenv("LLM_API_KEY", "shared")
	t.Setenv("LLM_BASE_URL", "https://proxy.test/v1")
	root := t.TempDir()
	// The editor is offered no sign-in under a reserved name.
	methods := signInMethods([]string{"chatgpt", envProfile, noModel})
	if len(methods) != 1 || methods[0].ID != "login-chatgpt" {
		t.Errorf("sign-in methods = %+v; want chatgpt alone", methods)
	}
	for _, name := range []string{envProfile, noModel} {
		if got := waiting(nib.ProfileState{Name: name, SignIn: true}, true); !strings.Contains(got, "rename the profile") {
			t.Errorf("the list says %q for a profile named %s; want it to say rename", got, name)
		}
	}
	// From the LLM_ variables, a near miss names a model.
	resolved, provider, err := startProvider(root)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newSession(t.Context(), root, "base", resolved, provider, choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close("other") })
	out := &shown{}
	if err := s.model(out, "gemini3"); err != nil || s.resolved.Model != "gemini3" || s.resolved.Profile != envProfile {
		t.Errorf("/model gemini3 from the environment: %v, now %s on %s; want the model set", err, s.resolved.Model, s.resolved.Profile)
	}
	if err := (loginCommand{s}).Handle(t.Context(), out, envProfile); err == nil || !strings.Contains(err.Error(), "is not a name a profile can be set up under") {
		t.Errorf("/login env: %v; want it refused", err)
	}
}
