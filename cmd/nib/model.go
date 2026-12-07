package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/kit/acp"
	"github.com/latebit-io/nib/kit/command"
	"github.com/latebit-io/nib/kit/nib"
)

// envProfile names a configuration that comes from the environment.
const envProfile = llmconfig.EnvProfile

// modelOption is the id of the editor's model setting.
const modelOption = "model"

// noModel is the model setting's value in a signed-out session.
const noModel = "none"

// notSaved starts the answer for a choice not saved.
const notSaved = "The choice was not saved: "

// savedForLater is the answer for a choice later sessions use.
const savedForLater = "Later sessions start with it."

// noProvider is the provider of a session without credentials.
type noProvider struct{}

// Stream implements [llm.Provider]: it always fails.
func (noProvider) Stream(context.Context, []llm.Message, []llm.ToolDef) (<-chan llm.StreamEvent, error) {
	return nil, errors.New("no model is set up: type /model to see the profiles")
}

// startProvider is newProvider, signed out when credentials are missing.
func startProvider(root string) (*llmconfig.Resolved, llm.Provider, error) {
	resolved, provider, err := newProvider(root)
	if errors.Is(err, errNoCredentials) && resolved != nil {
		return resolved, noProvider{}, nil
	}
	return resolved, provider, err
}

// signedOut reports a session that has no model yet.
func (s *session) signedOut() bool {
	_, out := s.provider.(noProvider)
	return out
}

// signedOutHelp says how to give the session a model.
func (s *session) signedOutHelp() string {
	switch r := s.resolved; {
	case r.OAuthProvider != "":
		return fmt.Sprintf("Profile %s is not signed in. /login %s signs in; /model lists the other profiles.", r.Profile, r.Profile)
	case named(r):
		return fmt.Sprintf("Profile %s has no API key. Run `nib login %s` in a terminal, or pick another profile with /model.%s",
			r.Profile, r.Profile, sharedKeyNote(r))
	}
	return "No model is set up. Type /model to see the profiles and how to set one up."
}

// reserved reports a name nib uses and no profile can.
func reserved(name string) bool {
	return name == envProfile || name == noModel
}

// named reports that r is a profile, not environment settings.
func named(r *llmconfig.Resolved) bool {
	return r != nil && r.Profile != "" && r.Profile != envProfile
}

// sharedKeyNote says LLM_API_KEY is set but not r's key.
func sharedKeyNote(r *llmconfig.Resolved) string {
	if !named(r) || r.APIKeyEnv == "" || r.APIKeyEnv == llmconfig.DefaultKeyEnv || os.Getenv(llmconfig.DefaultKeyEnv) == "" {
		return ""
	}
	return fmt.Sprintf(" %s is set, but %s reads its key from %s.", llmconfig.DefaultKeyEnv, r.Profile, r.APIKeyEnv)
}

// gate refuses prompts until the session has a model.
func (s *session) gate(next func(context.Context, string) (string, error)) func(context.Context, string) (string, error) {
	return func(ctx context.Context, text string) (string, error) {
		if s.signedOut() {
			switch err := s.reconnect(); {
			case errors.Is(err, errNoCredentials):
				return "", errors.New(s.signedOutHelp())
			case err != nil:
				return "", err
			}
		}
		return next(ctx, text)
	}
}

// reconnect picks up credentials added since the session started.
func (s *session) reconnect() error {
	resolved, provider, err := newProvider(s.root)
	if err != nil {
		return err
	}
	s.use(resolved, provider)
	return nil
}

// use makes provider the session's and tells the editor.
func (s *session) use(resolved *llmconfig.Resolved, provider llm.Provider) {
	s.assembly.SetProvider(provider)
	s.resolved, s.provider = resolved, provider
	if s.onModel != nil {
		s.onModel()
	}
}

// switchTo moves the session; fresh re-reads the current profile's credentials.
func (s *session) switchTo(profile, model string, fresh bool) (saved string, err error) {
	next := *s.resolved
	if profile != "" && (fresh || profile != s.resolved.Profile || s.signedOut()) {
		r, err := nib.UseProfile(s.root, profile)
		if err != nil {
			return "", err
		}
		next = *r
	}
	if model != "" {
		next.Model = model
	}
	// A setting the profile cannot run with is named.
	if err := next.Validate(); err != nil {
		return "", err
	}
	if !next.HasProvider() {
		who := "the session"
		if named(&next) {
			who = next.Profile
		}
		return "", fmt.Errorf("%s cannot run yet: %s", who, fix(next.Profile, next.OAuthProvider != "", true))
	}
	provider := next.NewProvider()
	if provider == nil {
		return "", fmt.Errorf("no provider could be built for %s with model %q", next.Profile, next.Model)
	}
	s.use(&next, provider)
	return saveChoice(s.root, &next, model), nil
}

// saveChoice saves the choice and says what later sessions do.
func saveChoice(root string, chosen *llmconfig.Resolved, model string) string {
	profile := chosen.Profile
	if !named(chosen) {
		return "It is not saved: with no profile chosen, sessions take the model from LLM_MODEL."
	}
	// Only a profile every project has is saved for all.
	if global, _ := llmconfig.Resolve(""); !slices.Contains(global.ProfileNames(), profile) {
		return "It is this project's profile, so the choice is not saved."
	}
	if err := llmconfig.SaveSelection(profile, model); err != nil {
		return notSaved + err.Error()
	}
	// The answer says what a new session here would run.
	switch start, err := nib.ResolveProvider(root); {
	case err != nil:
		return "It is saved, but a new session could not read its credentials: " + err.Error()
	case start.Profile != profile || start.Model != chosen.Model:
		return "It is saved, but the environment or this project's llm.json sets what sessions here start with."
	case !start.HasProvider():
		return "It is saved, but its credentials are gone: a new session would start signed out."
	}
	return savedForLater
}

// where names the profile a session runs on.
func where(r *llmconfig.Resolved) string {
	if !named(r) {
		return "from the environment's LLM_ variables"
	}
	return "on " + r.Profile
}

// switched says what the session runs now.
func (s *session) switched(saved string) string {
	text := fmt.Sprintf("Model is now %s %s. The conversation continues.", s.resolved.Model, where(s.resolved))
	return strings.TrimSpace(text + " " + saved)
}

// model is /model: lists profiles or switches profile and model.
func (s *session) model(sess command.Session, args string) error {
	fields := strings.Fields(args)
	var profile, model string
	switch len(fields) {
	case 0:
		return s.listModels(sess)
	case 1:
		var names []string
		for _, p := range nib.Profiles(s.root) {
			names = append(names, p.Name)
		}
		// A lone word is a profile when one matches.
		switch near := nearest(fields[0], names); {
		case reserved(fields[0]):
			return fmt.Errorf("%q is not a profile to switch to: /model lists them", fields[0])
		case slices.Contains(names, fields[0]):
			profile = fields[0]
		// On a profile, a near miss is refused.
		case near != "" && named(s.resolved):
			return fmt.Errorf("no profile is named %q: did you mean %s? A model is set with /model %s %s",
				fields[0], near, s.resolved.Profile, fields[0])
		default:
			model = fields[0]
		}
	case 2:
		profile, model = fields[0], fields[1]
		if reserved(profile) {
			return fmt.Errorf("%q is not a profile to switch to: /model lists them", profile)
		}
	default:
		return errors.New("usage: /model [profile] [model]")
	}
	// Naming the running profile alone changes nothing.
	if model == "" && profile == s.resolved.Profile && !s.signedOut() {
		sess.Display(fmt.Sprintf("Already on %s with model %s. To change the model, name it too: /model %s and the model.",
			profile, s.resolved.Model, profile))
		return nil
	}
	saved, err := s.switchTo(profile, model, false)
	if err != nil {
		return err
	}
	sess.Display(s.switched(saved))
	return nil
}

// nearest returns the name word is probably a typo of.
func nearest(word string, names []string) string {
	// A name is no typo of another name.
	if slices.Contains(names, word) {
		return ""
	}
	best, least := "", 3
	for _, name := range names {
		// Another letter case is the same name mistyped.
		if strings.EqualFold(word, name) {
			return name
		}
		// A typo keeps the length, give or take a letter.
		w, n := []rune(strings.ToLower(word)), []rune(strings.ToLower(name))
		if d := len(w) - len(n); len(w) < 5 || d < -1 || d > 1 {
			continue
		}
		if d := edits(w, n); d > 0 && d < least {
			best, least = name, d
		}
	}
	return best
}

// edits is the Levenshtein distance between a and b.
func edits(a, b []rune) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		diagonal := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			diagonal, row[j] = row[j], min(row[j]+1, row[j-1]+1, diagonal+cost)
		}
	}
	return row[len(b)]
}

// listModels shows what runs now and the profiles on offer.
func (s *session) listModels(sess command.Session) error {
	states := nib.Profiles(s.root)
	head := s.signedOutHelp()
	current := ""
	if !s.signedOut() {
		head = fmt.Sprintf("Model: %s %s.", s.resolved.Model, where(s.resolved))
	}
	// The running profile is starred and shown as it runs.
	if !s.signedOut() && named(s.resolved) {
		current = s.resolved.Profile
		for i := range states {
			if states[i].Name == current {
				states[i].Model, states[i].Ready, states[i].Fault = s.resolved.Model, true, ""
			}
		}
	}
	sess.Display(head + missingChoice(s.root) + "\n" + profileTable(states, current, true) +
		"\nSwitch with /model <profile> [model], or /model <model> for this profile's model.")
	return nil
}

// missingChoice says llm.json chooses a profile that does not exist.
func missingChoice(root string) string {
	cfg, _ := llmconfig.Resolve(root)
	if _, ok := cfg.Profiles[cfg.Active]; ok || cfg.Active == "" {
		return ""
	}
	return fmt.Sprintf("\nllm.json chooses the profile %q, which does not exist: sessions start as if none were chosen.", cfg.Active)
}

// fix says how a profile gets its credentials.
func fix(profile string, signIn, inSession bool) string {
	switch {
	case profile == "" || profile == envProfile:
		return "pick a profile with /model"
	case signIn && inSession:
		return "/login " + profile
	case signIn:
		return "nib login " + profile
	case inSession:
		return "nib login " + profile + " in a terminal"
	}
	return "nib login " + profile
}

// waiting says what a profile that is not ready needs.
func waiting(p nib.ProfileState, inSession bool) string {
	switch {
	case reserved(p.Name):
		return "cannot be set up under this name: rename the profile"
	case p.Fault != "":
		return "cannot run: " + p.Fault
	case p.SignIn:
		return "sign in: " + fix(p.Name, true, inSession)
	}
	return "needs a key: " + fix(p.Name, false, inSession)
}

// profileTable renders the profiles, the current one starred.
func profileTable(states []nib.ProfileState, current string, inSession bool) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	for _, p := range states {
		mark, state := " ", "ready"
		if p.Name == current {
			mark = "*"
		}
		if !p.Ready {
			state = waiting(p, inSession)
		}
		if _, err := fmt.Fprintf(w, "%s %s\t%s\t%s\n", mark, p.Name, p.Model, state); err != nil {
			return err.Error()
		}
	}
	if err := w.Flush(); err != nil {
		return err.Error()
	}
	return strings.TrimRight(b.String(), "\n")
}

// loginCommand is /login: a sign-in from inside the session.
type loginCommand struct{ session *session }

// Definition implements [command.Command].
func (loginCommand) Definition() command.Definition {
	return builtin("login", "Sign in to a model profile and switch to it: /login <profile>.")
}

// Handle implements [command.HandlerCommand].
func (c loginCommand) Handle(ctx context.Context, sess command.Session, args string) error {
	s := c.session
	name := strings.TrimSpace(args)
	if name == "" {
		return s.listModels(sess)
	}
	if reserved(name) {
		return fmt.Errorf("%q is not a name a profile can be set up under: rename the profile", name)
	}
	r, err := nib.UseProfile(s.root, name)
	if err != nil {
		return err
	}
	switch {
	case r.OAuthProvider != "":
		// Ctrl-C in the terminal session stops the sign-in.
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		ctx, release := cancelOn(ctx, s.interrupt)
		sess.Display("Signing in to " + name + "...")
		err := nib.Login(ctx, s.root, name, nib.LoginOptions{Notify: sess.Display})
		release()
		if err != nil {
			return fmt.Errorf("sign-in to %s: %w", name, err)
		}
	case !r.HasProvider():
		return fmt.Errorf("%s takes an API key, which is not typed here: run `nib login %s` in a terminal", name, name)
	}
	// The profile is read again, with the new token.
	saved, err := s.switchTo(name, "", true)
	if err != nil {
		return err
	}
	sess.Display(s.switched(saved))
	return nil
}

// modelSetting is the profiles as an editor setting.
func (s *session) modelSetting() acp.Option {
	opt := acp.Option{ID: modelOption, Name: "Model", Category: "model", Current: s.resolved.Profile}
	listed := false
	for _, p := range nib.Profiles(s.root) {
		// These two values name no profile in the setting.
		if reserved(p.Name) {
			continue
		}
		choice := acp.Choice{Value: p.Name, Name: p.Name + ": " + p.Model, Description: "ready"}
		switch {
		case p.Name == s.resolved.Profile && !s.signedOut() && named(s.resolved):
			listed = true
			choice.Name = p.Name + ": " + s.resolved.Model
		case !p.Ready:
			choice.Description = waiting(p, true)
		}
		opt.Choices = append(opt.Choices, choice)
	}
	switch {
	case s.signedOut():
		opt.Current = noModel
		opt.Choices = append([]acp.Choice{{Value: noModel, Name: "No model set up", Description: s.signedOutHelp()}}, opt.Choices...)
	case !listed:
		opt.Current = cmp.Or(s.resolved.Profile, envProfile)
		name := opt.Current + ": " + cmp.Or(s.resolved.Model, "custom")
		opt.Choices = append([]acp.Choice{{Value: opt.Current, Name: name, Description: "from the environment"}}, opt.Choices...)
	}
	return opt
}

// chooseSetting applies the editor's choice of a setting.
func (s *session) chooseSetting(id, value string) error {
	current := s.modelSetting().Current
	switch {
	case id != modelOption:
		return fmt.Errorf("no setting is named %q", id)
	case value == current:
		return nil
	case reserved(value):
		return errors.New("pick a model profile")
	}
	saved, err := s.switchTo(value, "", false)
	// A choice later sessions will not start with is said.
	if err == nil && saved != savedForLater {
		if s.say == nil {
			slog.Warn("the model choice is not what later sessions start with", "note", saved)
		} else {
			s.say(s.switched(saved))
		}
	}
	return err
}
