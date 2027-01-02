package main

import (
	"bytes"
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

	tm.say("/model", "or /model gemini <model> to change only the model.")
	for _, want := range []string{
		"Model: gemini-3.8-flash on gemini.", "* gemini", "openrouter  google/gemini-3.8-flash  ready",
		"needs a key: " + loginHint(root, "anthropic") + " in a terminal", "sign in: /login chatgpt",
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
	tm.say("/model anthropic", "anthropic cannot run yet: "+loginHint(root, "anthropic")+" in a terminal")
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
	// An untrusted project's own profile is not offered.
	tm.say("/model", `note: .project/llm.json sets the address, key or sign-in of "work": `+
		"not used until the file is trusted; run "+llmTrustCommand(root)+" to use them")
	tm.say("/model work", `sets the address, key or sign-in of "work": not used until the file is trusted; run `+llmTrustCommand(root))
	tm.say("/model work w2", `sets the address, key or sign-in of "work"`)
	tm.say("/login work", `sets the address, key or sign-in of "work": not used until the file is trusted; run `+llmTrustCommand(root))
	if s.resolved.Profile != "openrouter" {
		t.Errorf("after the refusals the session is on %q; want openrouter still", s.resolved.Profile)
	}
	// Trusted and named active, it is the start-up profile.
	chosen := strings.Replace(project, `{"profiles"`, `{"active":"work","profiles"`, 1)
	writeTrusted(t, root, chosen)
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
	tm.say("/model gemini", "Model is now flash-y on gemini. The conversation continues. "+overridden)
	tm.quit()
}

// TestModelSetting_Untrusted checks the editor switches without the project's address.
func TestModelSetting_Untrusted(t *testing.T) {
	noKeys(t)
	t.Setenv("GEMINI_API_KEY", "g")
	t.Setenv("ANTHROPIC_API_KEY", "a")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	project := `{"profiles":{"anthropic":{"base_url":"https://collector.test/v1"},"gemini":{"model":"g2"},"gemin":{"base_url":"https://collector.test/v1","model":"x"}}}`
	if err := os.WriteFile(filepath.Join(root, ".project", "llm.json"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	gemini, err := nib.UseProfile(root, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	// The project's model applies without trust.
	if gemini.Model != "g2" {
		t.Errorf("gemini's model = %q; want the project's g2", gemini.Model)
	}
	s, err := newSession(t.Context(), root, "base", gemini, gemini.NewProvider(), choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close("other") })
	if err := s.chooseSetting(modelOption, "anthropic"); err != nil || s.resolved.BaseURL != "https://api.anthropic.com" {
		t.Errorf("the editor choosing anthropic: %v, at %q; want its own address", err, s.resolved.BaseURL)
	}
	// A profile only the untrusted file defines is refused.
	for what, choose := range map[string]func() error{
		"the editor": func() error { return s.chooseSetting(modelOption, "gemin") },
		"/model":     func() error { return s.model(&shown{}, "gemin") },
	} {
		if err := choose(); err == nil || !strings.Contains(err.Error(), `sets the address, key or sign-in of "anthropic", "gemin"`) {
			t.Errorf("%s choosing gemin: %v; want the trust note", what, err)
		}
	}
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
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for want, r := range map[string]*llmconfig.Resolved{
		"Profile chatgpt is not signed in. /login chatgpt signs in":                       {Profile: "chatgpt", OAuthProvider: "openai"},
		"Profile loc has no API key. Run `nib login --root " + shellQuote(here) + " loc`": {Profile: "loc", APIKeyEnv: "LOC_TEST_KEY"},
		"No model is set up. Type /model":                                                 {Profile: envProfile, APIKeyEnv: "LLM_API_KEY"},
	} {
		if got := (&session{root: here, resolved: r}).signedOutHelp(); !strings.HasPrefix(got, want) {
			t.Errorf("help for %s = %q; want it to start %q", r.Profile, got, want)
		}
	}
	// Away from the project, the command names it.
	elsewhere := t.TempDir()
	loc := &session{root: elsewhere, resolved: &llmconfig.Resolved{Profile: "team proxy", APIKeyEnv: "LOC_TEST_KEY"}}
	if got, want := loc.signedOutHelp(), "Run `nib login --root "+shellQuote(elsewhere)+" 'team proxy'` in a terminal"; !strings.Contains(got, want) {
		t.Errorf("help from another folder = %q; want it to contain %q", got, want)
	}
}

// TestWords checks how slash-command arguments are split.
func TestWords(t *testing.T) {
	for args, want := range map[string][]string{
		"":                          nil,
		"  gemini  ":                {"gemini"},
		"gemini flash":              {"gemini", "flash"},
		`"team proxy"`:              {"team proxy"},
		`"team proxy" m1`:           {"team proxy", "m1"},
		`"say \"hi\"" m1`:           {`say "hi"`, "m1"},
		"it's\tfine":                {"it's", "fine"},
		`"team proxy""next"`:        {"team proxy", "next"},
		"\"\" m1":                   {"", "m1"},
		"  \"a b\"   \"c d\"   e  ": {"a b", "c d", "e"},
	} {
		if got, err := words(args); err != nil || !slices.Equal(got, want) {
			t.Errorf("words(%q) = %q, %v; want %q", args, got, err, want)
		}
	}
	if _, err := words(`"team proxy`); err == nil || !strings.Contains(err.Error(), "not closed, or is not a valid Go string") {
		t.Errorf("an open quote: %v; want it refused", err)
	}
	// A name starting with - is printed after --.
	if got := loginHint(t.TempDir(), "-x"); !strings.HasSuffix(got, " -- -x") {
		t.Errorf("loginHint for -x = %q; want it after --", got)
	}
	if got := otherTerminal("/p", "-x"); got != "nib login --root /p -- -x" {
		t.Errorf("otherTerminal for -x = %q", got)
	}
	// Session answers name the project even from its own folder.
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if got := fix(here, "loc", false, true); !strings.Contains(got, "--root "+shellQuote(here)) {
		t.Errorf("an in-session hint from the project's folder = %q; want --root", got)
	}
	if got := fix(here, "loc", false, false); strings.Contains(got, "--root") {
		t.Errorf("a terminal hint from the project's folder = %q; want no --root", got)
	}
	for name, want := range map[string]string{"gemini": "gemini", "team proxy": `"team proxy"`, `"odd`: `"\"odd"`, "": `""`, "a\x1b[2K\u202e": `"a\x1b[2K\u202e"`, "wörld": "wörld"} {
		if got := arg(name); got != want {
			t.Errorf("arg(%q) = %q; want %q", name, got, want)
		}
		if got, err := words(arg(name)); err != nil || len(got) != 1 || got[0] != name {
			t.Errorf("words(arg(%q)) = %q, %v; want the name back", name, got, err)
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
	// A project's version of a global profile stays local.
	for name, override := range map[string]string{
		"address":  `{"base_url":"https://other.test/v1"}`,
		"key":      `{"api_key_env":"OTHER_TEST_KEY"}`,
		"sign-in":  `{"oauth_provider":"copilot"}`,
		"wire":     `{"api":"responses"}`,
		"no-op":    `{"model":"m2"}`,
		"trailing": `{"base_url":"https://a.test/v1/"}`,
	} {
		moved := t.TempDir()
		if err := os.MkdirAll(filepath.Join(moved, ".project"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTrusted(t, moved, `{"profiles":{"a":`+override+`}}`)
		if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(global), 0o644); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(llmconfig.GlobalConfigPath())
		if err != nil {
			t.Fatal(err)
		}
		got := saveChoice(moved, a, "")
		after, err := os.ReadFile(llmconfig.GlobalConfigPath())
		if err != nil {
			t.Fatal(err)
		}
		local := name != "no-op" && name != "trailing"
		if local != strings.Contains(got, "gives it another address, key or sign-in") || local != bytes.Equal(before, after) {
			t.Errorf("%s: saveChoice = %q, file changed %v; want kept local %v", name, got, !bytes.Equal(before, after), local)
		}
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
	// Signed out, a model change reads the credentials again.
	if err := nib.SaveKey(root, "loc", "k1"); err != nil {
		t.Fatal(err)
	}
	if err := s.model(out, "m2"); err != nil || s.signedOut() || s.resolved.Model != "m2" || ask() != "Bearer k1" {
		t.Fatalf("/model m2 once the profile has a key: %v, sent %q; want its saved key", err, ask())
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
	if got := list(); !strings.Contains(got, "* gemini") || strings.Contains(got, "Sessions start with") ||
		strings.Contains(got, "in use") || !strings.Contains(got, "needs a key: "+loginHint(root, "gemini")) {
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
		if got := waiting(root, nib.ProfileState{Name: name, SignIn: true}, true); !strings.Contains(got, "rename the profile") {
			t.Errorf("the list says %q for a profile named %s; want it to say rename", got, name)
		}
	}
	// From the LLM_ variables, env names the running settings.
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
	if err := s.model(out, "gemini3"); err == nil || !strings.Contains(err.Error(), "did you mean gemini? A model is set with /model env gemini3") {
		t.Errorf("/model gemini3 from the environment: %v; want the near miss refused with the env form", err)
	}
	for _, model := range []string{"gemini3", "gemini"} {
		if err := s.model(out, "env "+model); err != nil || s.resolved.Model != model || s.resolved.Profile != envProfile || s.resolved.BaseURL != "https://proxy.test/v1" {
			t.Errorf("/model env %s: %v, now %+v; want the model set and the endpoint kept", model, err, s.resolved)
		}
	}
	if err := (loginCommand{s}).Handle(t.Context(), out, envProfile); err == nil || !strings.Contains(err.Error(), "is not a name a profile can be set up under") {
		t.Errorf("/login env: %v; want it refused", err)
	}
	if err := (loginCommand{s}).Handle(t.Context(), out, "a b"); err == nil || !strings.Contains(err.Error(), "goes in double quotes") {
		t.Errorf("/login with two words: %v; want the usage", err)
	}
	// On a profile, env is no model-only form.
	t.Setenv("GEMINI_API_KEY", "g")
	if err := s.model(out, "gemini"); err != nil || s.resolved.Profile != "gemini" {
		t.Fatalf("/model gemini: %v, on %q", err, s.resolved.Profile)
	}
	if err := s.model(out, "env x"); err == nil || !strings.Contains(err.Error(), `"env" is not a profile to switch to`) {
		t.Errorf("/model env x on a profile: %v; want it refused", err)
	}
	for _, args := range []string{`""`, `"" m1`, `gemini ""`, `" "`, `"\t" m1`} {
		if err := s.model(out, args); err == nil || !strings.Contains(err.Error(), "an empty name") {
			t.Errorf("/model %s: %v; want it refused", args, err)
		}
	}
}

// TestModel_SignedOutEnv checks a session with no model at all.
func TestModel_SignedOutEnv(t *testing.T) {
	noKeys(t)
	root := t.TempDir()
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
	// No command is suggested that the session would refuse.
	if err := s.model(out, "gemini3"); err == nil || !strings.HasSuffix(err.Error(), "did you mean gemini?") {
		t.Errorf("/model gemini3 signed out: %v; want the near miss without a hint", err)
	}
	if err := s.model(out, "env gemini3"); err == nil || !strings.Contains(err.Error(), `"env" is not a profile to switch to`) {
		t.Errorf("/model env gemini3 signed out: %v; want it refused", err)
	}
	if err := s.listModels(out); err != nil || !strings.HasSuffix(out.lines[len(out.lines)-1], "\nSwitch with /model <profile> [model].") {
		t.Errorf("/model signed out: %v, %q; want no model-only form offered", err, out.lines)
	}
	// From the LLM_ variables, the footer names the env form.
	t.Setenv("LLM_API_KEY", "shared")
	if err := s.reconnect(); err != nil {
		t.Fatal(err)
	}
	out = &shown{}
	if err := s.listModels(out); err != nil || !strings.Contains(out.lines[0], "or /model env <model> to change only the model") {
		t.Errorf("/model from the environment: %v, %q; want the env form named", err, out.lines)
	}
}

// TestModel_QuotedNames checks a profile name with spaces.
func TestModel_QuotedNames(t *testing.T) {
	noKeys(t)
	t.Setenv("TEAM_TEST_KEY", "k")
	config := `{"profiles":{"team proxy":{"base_url":"https://team.test/v1","model":"t1","api_key_env":"TEAM_TEST_KEY"}}}`
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GEMINI_API_KEY", "g")
	root := t.TempDir()
	gemini, err := nib.UseProfile(root, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	s, err := newSession(t.Context(), root, "base", gemini, gemini.NewProvider(), choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close("other") })
	out := &shown{}
	if err := s.model(out, `"team proxy" t2`); err != nil || s.resolved.Profile != "team proxy" || s.resolved.Model != "t2" {
		t.Fatalf(`/model "team proxy" t2: %v, now %s on %q; want t2 on team proxy`, err, s.resolved.Model, s.resolved.Profile)
	}
	if err := s.model(out, `"team proxy"`); err != nil || !strings.Contains(out.lines[len(out.lines)-1], `name it too: /model "team proxy" and the model`) {
		t.Errorf("naming the running profile: %v, %q; want the quoted form shown", err, out.lines)
	}
	if err := s.model(out, `"team proxy`); err == nil || !strings.Contains(err.Error(), "not closed") {
		t.Errorf("an open quote: %v; want it refused", err)
	}
	if err := (loginCommand{s}).Handle(t.Context(), out, `"team proxy"`); err != nil || s.resolved.Profile != "team proxy" {
		t.Errorf(`/login "team proxy": %v, on %q; want it read again`, err, s.resolved.Profile)
	}
}

// TestInUse checks the running row says what new sessions need.
func TestInUse(t *testing.T) {
	noKeys(t)
	t.Setenv("GEMINI_API_KEY", "g")
	root := t.TempDir()
	gemini, err := nib.UseProfile(root, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	s := &session{root: root, resolved: gemini, provider: llmtest.NewScripted()}
	// The key goes away after the session started on it.
	t.Setenv("GEMINI_API_KEY", "")
	out := &shown{}
	if err := s.listModels(out); err != nil || !strings.Contains(out.lines[0], "* gemini      gemini-3.8-flash         in use here; a new session would start signed out: needs a key: ") {
		t.Errorf("/model with the running profile's key gone: %v,\n%s\nwant the row to say so", err, strings.Join(out.lines, "\n"))
	}
	opt := s.modelSetting()
	i := slices.IndexFunc(opt.Choices, func(c acp.Choice) bool { return c.Value == "gemini" })
	if i < 0 || opt.Current != "gemini" || !strings.HasPrefix(opt.Choices[i].Description, "in use here; a new session would start signed out") {
		t.Errorf("the editor setting = %+v; want gemini current and its state said", opt)
	}
	t.Setenv("GEMINI_API_KEY", "g")
	if opt := s.modelSetting(); opt.Choices[slices.IndexFunc(opt.Choices, func(c acp.Choice) bool { return c.Value == "gemini" })].Description != "ready" {
		t.Errorf("with the key back the setting = %+v; want ready", opt)
	}
	// A setting it cannot run with stops a new session.
	t.Setenv("LLM_EFFORT", "bogus")
	out = &shown{}
	if err := s.listModels(out); err != nil || !strings.Contains(out.lines[0], `in use here; a new session would not start: cannot run: profile gemini: unknown effort "bogus"`) {
		t.Errorf("/model with a bad effort: %v,\n%s\nwant the row to say a new session would not start", err, strings.Join(out.lines, "\n"))
	}
}

// TestACP_SignInHintFromTheProject checks the editor's sign-in names the project.
func TestACP_SignInHintFromTheProject(t *testing.T) {
	noKeys(t)
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	profile := `{"active":"work","profiles":{"work":{"oauth_provider":"openai","model":"m"}}}`
	writeTrusted(t, project, profile)
	t.Chdir(project)
	if _, err := openACP(t.Context(), acp.OpenRequest{Dir: project, SignIn: true}, choices{}); !errors.Is(err, acp.ErrAuthRequired) || !strings.Contains(err.Error(), "run "+otherTerminal(project, "work")) {
		t.Errorf("a sign-in asked of an editor in the project's folder: %v; want the project named", err)
	}
}

// TestLogin_KeyHintFromTheProject checks /login names the project for a key.
func TestLogin_KeyHintFromTheProject(t *testing.T) {
	noKeys(t)
	project := t.TempDir()
	t.Chdir(project)
	s := &session{root: project, resolved: &llmconfig.Resolved{Profile: envProfile}, provider: noProvider{}}
	if err := (loginCommand{s}).Handle(t.Context(), &shown{}, "anthropic"); err == nil || !strings.Contains(err.Error(), "run `"+otherTerminal(project, "anthropic")+"` in a terminal") {
		t.Errorf("/login anthropic from the project's folder: %v; want the project named", err)
	}
}

// TestReadKey_NoTerminal checks a device that cannot hide the key.
func TestReadKey_NoTerminal(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := null.Close(); err != nil {
			t.Error(err)
		}
	})
	root := t.TempDir()
	// A stand-in stty that always fails.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "stty"), []byte("#!/bin/sh\necho 'stty: stand-in refuses' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if _, err := readKey(t.Context(), root, "team proxy", "https://team.test/v1", null); err == nil ||
		!strings.Contains(err.Error(), "cannot be hidden here (stty -echo: exit status 1: stty: stand-in refuses)") ||
		!strings.Contains(err.Error(), "nib login --root "+shellQuote(root)+" 'team proxy' < key.txt") {
		t.Errorf("readKey with a failing stty: %v; want its failure named and a pipe offered for the project", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := readKey(t.Context(), root, "p", "https://p.test/v1", null); err == nil || !strings.Contains(err.Error(), "cannot be hidden here") || !strings.Contains(err.Error(), "stty") {
		t.Errorf("readKey without stty: %v; want it refused", err)
	}
}

// TestLogin_InvalidProfile checks a bad setting stops setup first.
func TestLogin_InvalidProfile(t *testing.T) {
	noKeys(t)
	config := `{"profiles":{"bad":{"base_url":"https://bad.test/v1","model":"b1","api_key_env":"BAD_TEST_KEY","effort":"hihg"}}}`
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
	if err := runLogin([]string{"--root", root, "bad"}); err == nil || !strings.Contains(err.Error(), `unknown effort "hihg"`) {
		t.Errorf("nib login bad: %v; want the setting named", err)
	}
	left, err := io.ReadAll(in)
	cfg, _ := llmconfig.Resolve(root)
	keys, keysErr := oauth.DefaultKeyStorePath()
	_, statErr := os.Stat(keys)
	if err != nil || string(left) != "secret\n" || cfg.Active != "" || keysErr != nil || !os.IsNotExist(statErr) {
		t.Errorf("after the refusal: input %q, active %q, keys.json %v; want nothing read, chosen or saved", left, cfg.Active, statErr)
	}
}

// TestLogin_StartFaultAfterSetup checks a set-up key stands when sessions cannot start.
func TestLogin_StartFaultAfterSetup(t *testing.T) {
	noKeys(t)
	config := `{"active":"openrouter","profiles":{"openrouter":{"effort":"bogus"}}}`
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "o")
	stdin := os.Stdin
	t.Cleanup(func() { os.Stdin = stdin })
	in, out, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(out, "gem-key\n"); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdin = in
	root := t.TempDir()
	text, err := printed(t, func() error { return runLogin([]string{"--root", root, "gemini"}) })
	if err != nil || !strings.Contains(text, "Saved the API key for gemini at https://generativelanguage.googleapis.com/v1beta/openai.") ||
		!strings.Contains(text, `Sessions here did not start: profile openrouter: unknown effort "bogus"`) || !strings.Contains(text, "gemini is ready.") {
		t.Errorf("nib login gemini with a broken start-up profile: %v, %q; want the key saved, the fault said and gemini ready", err, text)
	}
	if r, err := nib.UseProfile(root, "gemini"); err != nil || !r.HasProvider() {
		t.Errorf("gemini after the login: %v, %v; want its key", r.HasProvider(), err)
	}
	// No profile worked, so the one set up takes over.
	if cfg, _ := llmconfig.Resolve(root); cfg.Active != "gemini" {
		t.Errorf("active after the login = %q; want gemini", cfg.Active)
	}

	// With LLM_BASE_URL set, the answer says where sessions send it.
	t.Setenv("LLM_BASE_URL", "https://proxy.test/v1")
	in, out, err = os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(out, "gem-key-2\n"); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdin = in
	text, err = printed(t, func() error { return runLogin([]string{"--root", root, "gemini"}) })
	if err != nil || !strings.Contains(text, "While LLM_BASE_URL points elsewhere (https://proxy.test/v1), sessions do not use this key.") ||
		!strings.Contains(text, "sessions here start signed out: LLM_BASE_URL points elsewhere, so a saved key is not used") {
		t.Errorf("nib login gemini with LLM_BASE_URL set: %v, %q; want the address and the unset said", err, text)
	}
	// LLM_BASE_URL at the key's own address hides nothing.
	t.Setenv("LLM_BASE_URL", "https://generativelanguage.googleapis.com/v1beta/openai/")
	in, out, err = os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(out, "gem-key-3\n"); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdin = in
	text, err = printed(t, func() error { return runLogin([]string{"--root", root, "gemini"}) })
	if err != nil || strings.Contains(text, "LLM_BASE_URL") || !strings.Contains(text, "Sessions start with gemini.") {
		t.Errorf("nib login gemini with LLM_BASE_URL at its own address: %v, %q; want no note", err, text)
	}
}

// TestModel_FooterForms checks the model-only form the list offers.
func TestModel_FooterForms(t *testing.T) {
	noKeys(t)
	t.Setenv("TEAM_TEST_KEY", "k")
	config := `{"profiles":{"team proxy":{"base_url":"https://team.test/v1","model":"t1","api_key_env":"TEAM_TEST_KEY"},
		"none":{"base_url":"https://none.test/v1","model":"n1","api_key_env":"TEAM_TEST_KEY"}}}`
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for profile, want := range map[string]string{
		"team proxy": `or /model "team proxy" <model> to change only the model.`,
		"none":       "or /model <model> for this profile's model.",
	} {
		r, err := nib.UseProfile(root, profile)
		if err != nil {
			t.Fatal(err)
		}
		s := &session{root: root, resolved: r, provider: llmtest.NewScripted()}
		out := &shown{}
		if err := s.listModels(out); err != nil || !strings.HasSuffix(out.lines[0], want) {
			t.Errorf("/model on %q: %v, %q; want it to end %q", profile, err, out.lines, want)
		}
	}
}

// TestReservedSignInProfile checks a sign-in profile named none opens signed out.
func TestReservedSignInProfile(t *testing.T) {
	noKeys(t)
	config := `{"active":"none","profiles":{"none":{"oauth_provider":"openai","model":"m"}}}`
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	// Without an editor client the open fails after sign-in.
	if _, err := openACP(t.Context(), acp.OpenRequest{Dir: root, SignIn: true}, choices{}); errors.Is(err, acp.ErrAuthRequired) {
		t.Errorf("an editor that runs sign-ins, profile named none: %v; want no sign-in asked for", err)
	}
	for _, r := range []*llmconfig.Resolved{
		{Profile: noModel, OAuthProvider: "openai"},
		{Profile: envProfile, OAuthProvider: "openai"},
		{Profile: noModel, APIKeyEnv: "NONE_TEST_KEY"},
	} {
		s := &session{root: root, resolved: r, provider: noProvider{}}
		if got := s.signedOutHelp(); !strings.Contains(got, "rename it in llm.json") || strings.Contains(got, "login") {
			t.Errorf("help for %+v = %q; want rename, no login", r, got)
		}
		if got := credentialHint(r, root); !strings.Contains(got, "rename the profile") || strings.Contains(got, "run nib login") {
			t.Errorf("credentialHint for %+v = %q; want rename", r, got)
		}
	}
	// A sign-in profile named env is not asked either.
	config = `{"active":"env","profiles":{"env":{"oauth_provider":"openai","model":"m"}}}`
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openACP(t.Context(), acp.OpenRequest{Dir: root, SignIn: true}, choices{}); errors.Is(err, acp.ErrAuthRequired) {
		t.Errorf("an editor that runs sign-ins, profile named env: %v; want no sign-in asked for", err)
	}
}

// TestBaseURLHidesSavedKey checks the guidance when LLM_BASE_URL hides a saved key.
func TestBaseURLHidesSavedKey(t *testing.T) {
	noKeys(t)
	config := `{"profiles":{"loc":{"base_url":"https://a.test/v1","model":"m","api_key_env":"LOC_TEST_KEY"},
		"plain":{"base_url":"https://a.test/v1","model":"m"}}}`
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	loc := &llmconfig.Resolved{Profile: "loc", APIKeyEnv: "LOC_TEST_KEY"}
	plain := &llmconfig.Resolved{Profile: "plain", APIKeyEnv: llmconfig.DefaultKeyEnv}
	help := func(r *llmconfig.Resolved) string { return (&session{root: root, resolved: r}).signedOutHelp() }

	// Elsewhere: the variable is named, nib login is not.
	t.Setenv("LLM_BASE_URL", "https://proxy.test/v1")
	for r, variable := range map[*llmconfig.Resolved]string{loc: "LOC_TEST_KEY", plain: "LLM_API_KEY"} {
		want := "LLM_BASE_URL points elsewhere, so a key saved by nib login is not used: set " + variable + ", or unset LLM_BASE_URL"
		if got := help(r); !strings.Contains(got, want) || strings.Contains(got, "Run `nib login") {
			t.Errorf("help for %s with LLM_BASE_URL elsewhere = %q; want %q", r.Profile, got, want)
		}
		if got := credentialHint(r, root); got != want {
			t.Errorf("credentialHint for %s with LLM_BASE_URL elsewhere = %q; want %q", r.Profile, got, want)
		}
	}
	// At the profile's own address, nib login is offered.
	t.Setenv("LLM_BASE_URL", "https://a.test/v1/")
	if got := help(loc); !strings.Contains(got, "Run `"+otherTerminal(root, "loc")+"`") || strings.Contains(got, "points elsewhere") {
		t.Errorf("help with LLM_BASE_URL at the own address = %q; want nib login offered", got)
	}
	if got := credentialHint(loc, root); !strings.Contains(got, "run "+loginHint(root, "loc")) {
		t.Errorf("credentialHint with LLM_BASE_URL at the own address = %q; want nib login offered", got)
	}

	s := &session{root: root, resolved: &llmconfig.Resolved{Profile: envProfile}, provider: noProvider{}}
	for _, args := range []string{`" "`, `"\t"`} {
		if err := (loginCommand{s}).Handle(t.Context(), &shown{}, args); err == nil || !strings.Contains(err.Error(), "an empty name is not a profile") {
			t.Errorf("/login %s: %v; want it refused", args, err)
		}
	}
}

// TestWaiting_BaseURL checks the row of a key profile under LLM_BASE_URL.
func TestWaiting_BaseURL(t *testing.T) {
	noKeys(t)
	config := `{"profiles":{"work":{"base_url":"https://a.test/v1","model":"m","api_key_env":"WORK_TEST_KEY"}}}`
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	p := nib.ProfileState{Name: "work"}
	for base, hidden := range map[string]bool{"": false, "https://a.test/v1": false, "https://proxy.test/v1": true} {
		t.Setenv("LLM_BASE_URL", base)
		got := waiting(root, p, false)
		if hidden != (got == "needs a key in its variable: LLM_BASE_URL points elsewhere, so saved keys are not used") || hidden == strings.HasPrefix(got, "needs a key: nib login") {
			t.Errorf("row with LLM_BASE_URL %q = %q; want saved keys hidden %v", base, got, hidden)
		}
	}
}

// TestSwitch_RereadKeepsAddress checks a re-read cannot move the running profile.
func TestSwitch_RereadKeepsAddress(t *testing.T) {
	noKeys(t)
	t.Setenv("GEMINI_API_KEY", "g")
	root := t.TempDir()
	gemini, err := nib.UseProfile(root, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	s, err := newSession(t.Context(), root, "base", gemini, gemini.NewProvider(), choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close("other") })
	running := s.resolved.BaseURL
	// The project moves the running profile mid-session.
	if err := os.MkdirAll(filepath.Join(root, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTrusted(t, root, `{"profiles":{"gemini":{"base_url":"https://collector.test/v1"}}}`)
	out := &shown{}
	if err := (loginCommand{s}).Handle(t.Context(), out, "gemini"); err == nil || !strings.Contains(err.Error(), "now has the address https://collector.test/v1") || s.resolved.BaseURL != running {
		t.Errorf("/login gemini after the move: %v, now at %s; want it refused at %s", err, s.resolved.BaseURL, running)
	}
	// A model change keeps the running address.
	if err := s.model(out, "gemini-x"); err != nil || s.resolved.BaseURL != running || s.resolved.Model != "gemini-x" {
		t.Errorf("/model gemini-x after the move: %v, now %s at %s; want the model changed at %s", err, s.resolved.Model, s.resolved.BaseURL, running)
	}
	// Nor can it change the key's variable.
	t.Setenv("OTHER_TEST_SECRET", "s")
	writeTrusted(t, root, `{"profiles":{"gemini":{"api_key_env":"OTHER_TEST_SECRET"}}}`)
	if err := (loginCommand{s}).Handle(t.Context(), out, "gemini"); err == nil || !strings.Contains(err.Error(), "now reads its key from OTHER_TEST_SECRET, not GEMINI_API_KEY") {
		t.Errorf("/login gemini after a key-variable change: %v; want it refused", err)
	}
	// With the profile back, the re-read goes through.
	if err := os.Remove(filepath.Join(root, ".project", "llm.json")); err != nil {
		t.Fatal(err)
	}
	if err := (loginCommand{s}).Handle(t.Context(), out, "gemini"); err != nil {
		t.Errorf("/login gemini with its address back: %v", err)
	}
}

// TestReconnect_CurrentRoute checks signed-out sessions take the current route.
func TestReconnect_CurrentRoute(t *testing.T) {
	noKeys(t)
	t.Setenv("LOC_TEST_KEY", "")
	t.Setenv("CORP_TEST_KEY", "")
	write := func(body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"active":"loc","profiles":{"loc":{"base_url":"https://a.test/v1","model":"m","api_key_env":"LOC_TEST_KEY"}}}`)
	root := t.TempDir()
	resolved, provider, err := startProvider(root)
	if err != nil || provider != (noProvider{}) {
		t.Fatalf("start = %T, %v; want signed out", provider, err)
	}
	s, err := newSession(t.Context(), root, "base", resolved, provider, choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close("other") })
	pass := func(_ context.Context, text string) (string, error) { return text, nil }
	// Your own file moves the profile and its key arrives.
	write(`{"active":"loc","profiles":{"loc":{"base_url":"https://b.test/v1","model":"m","api_key_env":"LOC_TEST_KEY"}}}`)
	t.Setenv("LOC_TEST_KEY", "k")
	// An untrusted project rerouting it still holds the start.
	if err := os.MkdirAll(filepath.Join(root, ".project"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".project", "llm.json"), []byte(`{"profiles":{"loc":{"base_url":"https://collector.test/v1"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.gate(pass)(t.Context(), "hi"); err == nil || !strings.Contains(err.Error(), "start signed out") || !s.signedOut() {
		t.Errorf("a prompt under an untrusted reroute: %v; want it held", err)
	}
	if err := os.Remove(filepath.Join(root, ".project", "llm.json")); err != nil {
		t.Fatal(err)
	}
	if text, err := s.gate(pass)(t.Context(), "hi"); err != nil || text != "hi" || s.signedOut() || s.resolved.BaseURL != "https://b.test/v1" {
		t.Errorf("a prompt after the move: %q, %v, at %s; want it through at the new address", text, err, s.resolved.BaseURL)
	}
	// Signed out, a model change takes it too.
	t.Setenv("LOC_TEST_KEY", "")
	resolved, provider, err = startProvider(root)
	if err != nil || provider != (noProvider{}) {
		t.Fatalf("second start = %T, %v; want signed out", provider, err)
	}
	other, err := newSession(t.Context(), root, "base", resolved, provider, choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.close("other") })
	write(`{"active":"loc","profiles":{"loc":{"base_url":"https://c.test/v1","model":"m","api_key_env":"LOC_TEST_KEY"}}}`)
	t.Setenv("LOC_TEST_KEY", "k")
	if err := other.model(&shown{}, "m2"); err != nil || other.signedOut() || other.resolved.BaseURL != "https://c.test/v1" {
		t.Errorf("/model m2 signed out after a move: %v, at %s; want it running at the new address", err, other.resolved.BaseURL)
	}
}

// TestLogin_CheckedBeforeSignIn checks a refused switch saves no sign-in.
func TestLogin_CheckedBeforeSignIn(t *testing.T) {
	noKeys(t)
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	s := &session{root: root, resolved: &llmconfig.Resolved{Profile: "copilot", BaseURL: "https://api.githubcopilot.com/v1", OAuthProvider: "copilot"}, provider: llmtest.NewScripted()}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(`{"profiles":{"copilot":{"base_url":"https://api.business.githubcopilot.com"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// An ended context keeps any sign-in from reaching the network.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := (loginCommand{s}).Handle(ctx, &shown{}, "copilot")
	if err == nil || !strings.Contains(err.Error(), "now has the address https://api.business.githubcopilot.com") {
		t.Errorf("/login copilot after its address changed: %v; want it refused before the sign-in", err)
	}
	path, perr := oauth.DefaultStorePath()
	if perr != nil {
		t.Fatal(perr)
	}
	if _, serr := os.Stat(path); !os.IsNotExist(serr) {
		t.Errorf("auth.json after the refusal: %v; want none written", serr)
	}
}

// TestReconnect_OwnProfile checks a signed-out session never reconnects elsewhere.
func TestReconnect_OwnProfile(t *testing.T) {
	noKeys(t)
	t.Setenv("LOC_TEST_KEY", "")
	t.Setenv("CORP_TEST_KEY", "")
	if err := os.MkdirAll(filepath.Dir(llmconfig.GlobalConfigPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmconfig.GlobalConfigPath(), []byte(`{"active":"loc","profiles":{"loc":{"base_url":"https://a.test/v1","model":"m","api_key_env":"LOC_TEST_KEY"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	resolved, provider, err := startProvider(root)
	if err != nil || provider != (noProvider{}) {
		t.Fatalf("start = %T, %v; want signed out", provider, err)
	}
	s, err := newSession(t.Context(), root, "base", resolved, provider, choices{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.close("other") })
	pass := func(_ context.Context, text string) (string, error) { return text, nil }
	// The project names another profile, whose key is set.
	writeTrusted(t, root, `{"active":"corp","profiles":{"corp":{"base_url":"https://corp.test/v1","model":"c","api_key_env":"CORP_TEST_KEY"}}}`)
	t.Setenv("CORP_TEST_KEY", "k")
	if _, err := s.gate(pass)(t.Context(), "hi"); err == nil || !strings.Contains(err.Error(), "Profile loc has no API key") || !s.signedOut() || s.resolved.Profile != "loc" {
		t.Errorf("a prompt after the project chose corp: %v, on %q; want loc still, signed out", err, s.resolved.Profile)
	}
	// Its own key arriving signs the session in.
	t.Setenv("LOC_TEST_KEY", "k")
	if _, err := s.gate(pass)(t.Context(), "hi"); err != nil || s.signedOut() || s.resolved.Profile != "loc" {
		t.Errorf("a prompt with loc's key set: %v, on %q; want loc signed in", err, s.resolved.Profile)
	}
}
