package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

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
	case misnamed(r):
		return fmt.Sprintf("Profile %s cannot be set up under that name: rename it in llm.json, or pick another profile with /model.", r.Profile)
	case r.OAuthProvider != "":
		return fmt.Sprintf("Profile %s is not signed in. /login %s signs in; /model lists the other profiles.", r.Profile, arg(r.Profile))
	case named(r) && savedKeyHidden(s.root, r.Profile):
		return fmt.Sprintf("Profile %s has no API key. %s, or pick another profile with /model.", r.Profile, hiddenKeyHint(r))
	case named(r):
		return fmt.Sprintf("Profile %s has no API key. Run `%s` in a terminal, or pick another profile with /model.%s",
			r.Profile, otherTerminal(s.root, r.Profile), sharedKeyNote(r))
	}
	return "No model is set up. Type /model to see the profiles and how to set one up."
}

// savedKeyHidden reports LLM_BASE_URL away from profile's own address.
func savedKeyHidden(root, profile string) bool {
	base := os.Getenv("LLM_BASE_URL")
	if base == "" {
		return false
	}
	own, err := nib.KeyEndpoint(root, profile)
	return err == nil && strings.TrimRight(base, "/") != own
}

// hiddenKeyHint says how r gets a key, saved ones hidden.
func hiddenKeyHint(r *llmconfig.Resolved) string {
	return fmt.Sprintf("LLM_BASE_URL points elsewhere, so a key saved by nib login is not used: set %s, or unset LLM_BASE_URL",
		cmp.Or(r.APIKeyEnv, llmconfig.DefaultKeyEnv))
}

// loginHint is the nib login command for root's profile, here.
func loginHint(root, profile string) string {
	return "nib login " + rootArg(root) + operand(profile)
}

// otherTerminal is the nib login command for any terminal's folder.
func otherTerminal(root, profile string) string {
	return "nib login --root " + shellQuote(root) + " " + operand(profile)
}

// operand is profile as a last argument, never a flag.
func operand(profile string) string {
	if strings.HasPrefix(profile, "-") {
		return "-- " + shellQuote(profile)
	}
	return shellQuote(profile)
}

// arg is name as typed in a slash command.
func arg(name string) string {
	if name == "" || strings.HasPrefix(name, `"`) || strings.ContainsFunc(name, unicode.IsSpace) {
		return strconv.Quote(name)
	}
	return name
}

// words splits a slash command's arguments; double quotes group words.
func words(args string) ([]string, error) {
	var out []string
	rest := strings.TrimSpace(args)
	for rest != "" {
		var word string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return nil, fmt.Errorf("a quoted name in %q is not closed, or is not a valid Go string", args)
			}
			if word, err = strconv.Unquote(quoted); err != nil {
				return nil, fmt.Errorf("the quoted name %s cannot be read: %w", quoted, err)
			}
			rest = rest[len(quoted):]
		} else {
			end := strings.IndexFunc(rest, unicode.IsSpace)
			if end < 0 {
				end = len(rest)
			}
			word, rest = rest[:end], rest[end:]
		}
		out = append(out, word)
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
	}
	return out, nil
}

// reserved reports a name nib uses and no profile can.
func reserved(name string) bool {
	return name == envProfile || name == noModel
}

// misnamed reports a reserved-name profile that needs setting up.
func misnamed(r *llmconfig.Resolved) bool {
	return r != nil && (r.Profile == noModel || (r.Profile == envProfile && r.OAuthProvider != ""))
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
	read := nib.ResolveProvider
	// A named session recovers its own profile, never another.
	if named(s.resolved) {
		read = func(root string) (*llmconfig.Resolved, error) { return nib.UseProfile(root, s.resolved.Profile) }
	}
	r, err := read(s.root)
	if err != nil {
		return setupErr("%v", err)
	}
	if err := s.keepsRunning(r); err != nil {
		return err
	}
	resolved, provider, err := buildProvider(s.root, r)
	if err != nil {
		return err
	}
	s.use(resolved, provider)
	return nil
}

// keepsRunning refuses r moving the running profile's address or key.
func (s *session) keepsRunning(r *llmconfig.Resolved) error {
	if r.Profile != s.resolved.Profile {
		return nil
	}
	if moved := strings.TrimRight(r.BaseURL, "/"); moved != strings.TrimRight(s.resolved.BaseURL, "/") {
		return fmt.Errorf("%s now has the address %s, not %s as when the session started: start a new session to use it",
			r.Profile, moved, s.resolved.BaseURL)
	}
	if r.APIKeyEnv != s.resolved.APIKeyEnv {
		return fmt.Errorf("%s now reads its key from %s, not %s as when the session started: start a new session to use it",
			r.Profile, cmp.Or(r.APIKeyEnv, "a sign-in"), cmp.Or(s.resolved.APIKeyEnv, "a sign-in"))
	}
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
	// Signed out, a model change reads the profile again.
	if profile == "" && s.signedOut() && named(s.resolved) {
		profile = s.resolved.Profile
	}
	if profile != "" && profile != s.resolved.Profile && projectSet(s.root, profile) {
		return "", projectSetError(profile)
	}
	if profile != "" && (fresh || profile != s.resolved.Profile || s.signedOut()) {
		r, err := nib.UseProfile(s.root, profile)
		if err != nil {
			return "", err
		}
		if err := s.keepsRunning(r); err != nil {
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
		return "", fmt.Errorf("%s cannot run yet: %s", who, fix(s.root, next.Profile, next.OAuthProvider != "", true))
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
	// Only a profile every project shares unchanged is saved.
	global, _ := llmconfig.Resolve("")
	here, _ := llmconfig.Resolve(root)
	switch own, ok := global.Profiles[profile]; {
	case !ok:
		return "It is this project's profile, so the choice is not saved."
	case !sameProvider(own, here.Profiles[profile]):
		return "This project's llm.json gives it another address, key or sign-in, so the choice is not saved."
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
	case !start.HasProvider() && savedKeyHidden(root, profile):
		return "It is saved, but sessions here start signed out: LLM_BASE_URL points elsewhere, so a saved key is not used."
	case !start.HasProvider():
		return "It is saved, but its credentials are gone: a new session would start signed out."
	}
	return savedForLater
}

// projectSet reports a profile whose credentials' destination root's project chose.
func projectSet(root, profile string) bool {
	global, _ := llmconfig.Resolve("")
	here, _ := llmconfig.Resolve(root)
	return projectLocked(global, here, profile)
}

// projectLocked is projectSet for configurations already read.
func projectLocked(global, here *llmconfig.Config, profile string) bool {
	// An unknown name, or the start-up profile, is not locked.
	if _, known := here.Profiles[profile]; !known || here.Active == profile {
		return false
	}
	own, ok := global.Profiles[profile]
	return !ok || !sameProvider(own, here.Profiles[profile])
}

// projectSetNote describes a project-set profile in lists.
const projectSetNote = "set by this project's llm.json: start a session on it to use it"

// projectSetError refuses a mid-session switch to a project-set profile.
func projectSetError(profile string) error {
	return fmt.Errorf("%s gets its address, key or sign-in from this project's llm.json, so it is not switched to "+
		"mid-session: to use it, name it as \"active\" there and start a new session", profile)
}

// sameProvider reports a and b sharing address, key and sign-in.
func sameProvider(a, b llmconfig.Profile) bool {
	address := func(p llmconfig.Profile) string {
		return strings.TrimRight(cmp.Or(p.BaseURL, llmconfig.DefaultBaseURL), "/")
	}
	return address(a) == address(b) && a.APIKeyEnv == b.APIKeyEnv && a.OAuthProvider == b.OAuthProvider && a.API == b.API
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
	fields, err := words(args)
	switch {
	case err != nil:
		return err
	case slices.ContainsFunc(fields, func(f string) bool { return strings.TrimSpace(f) == "" }):
		return errors.New("an empty name is neither a profile nor a model")
	}
	// here is how the running settings are named in /model.
	here := s.resolved.Profile
	if !named(s.resolved) {
		here = envProfile
	}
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
		case near != "":
			hint := ""
			if !s.signedOut() {
				hint = fmt.Sprintf(" A model is set with /model %s %s", arg(here), arg(fields[0]))
			}
			return fmt.Errorf("no profile is named %q: did you mean %s?%s", fields[0], arg(near), hint)
		default:
			model = fields[0]
		}
	case 2:
		profile, model = fields[0], fields[1]
		switch {
		// env names the LLM_ variables' settings, which are kept.
		case profile == envProfile && here == envProfile && !s.signedOut():
			profile = ""
		case reserved(profile):
			return fmt.Errorf("%q is not a profile to switch to: /model lists them", profile)
		}
	default:
		return errors.New(`usage: /model [profile] [model]; a name with spaces goes in double quotes`)
	}
	// Naming the running profile alone changes nothing.
	if model == "" && profile == s.resolved.Profile && !s.signedOut() {
		sess.Display(fmt.Sprintf("Already on %s with model %s. To change the model, name it too: /model %s and the model.",
			profile, s.resolved.Model, arg(profile)))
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
		// A name differing only in letter case matches.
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
	// The running profile is starred and shows its running model.
	if !s.signedOut() && named(s.resolved) {
		current = s.resolved.Profile
		for i := range states {
			if states[i].Name == current {
				states[i].Model = s.resolved.Model
			}
		}
	}
	// The two-word form changes only the model.
	footer := "Switch with /model <profile> [model]."
	if !s.signedOut() || named(s.resolved) {
		here := envProfile
		if named(s.resolved) {
			here = s.resolved.Profile
		}
		footer = fmt.Sprintf("Switch with /model <profile> [model], or /model %s <model> to change only the model.", arg(here))
		// A profile named none is not named on /model.
		if here == noModel {
			footer = "Switch with /model <profile> [model], or /model <model> for this profile's model."
		}
	}
	sess.Display(head + missingChoice(s.root) + "\n" + profileTable(s.root, states, current, true) + "\n" + footer)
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

// fix says how root's profile gets its credentials.
func fix(root, profile string, signIn, inSession bool) string {
	switch {
	case profile == "" || profile == envProfile:
		return "pick a profile with /model"
	case signIn && inSession:
		return "/login " + arg(profile)
	case inSession:
		return otherTerminal(root, profile) + " in a terminal"
	}
	return loginHint(root, profile)
}

// waiting says what a profile that is not ready needs.
func waiting(root string, p nib.ProfileState, inSession bool) string {
	switch {
	case reserved(p.Name):
		return "cannot be set up under this name: rename the profile"
	case p.Fault != "":
		return "cannot run: " + p.Fault
	case p.SignIn:
		return "sign in: " + fix(root, p.Name, true, inSession)
	case savedKeyHidden(root, p.Name):
		return "needs a key in its variable: LLM_BASE_URL points elsewhere, so saved keys are not used"
	}
	return "needs a key: " + fix(root, p.Name, false, inSession)
}

// inUse describes the running profile; new sessions may differ.
func inUse(root string, p nib.ProfileState, inSession bool) string {
	switch {
	case p.Ready:
		return "ready"
	case p.Fault != "":
		return "in use here; a new session would not start: " + waiting(root, p, inSession)
	}
	return "in use here; a new session would start signed out: " + waiting(root, p, inSession)
}

// profileTable renders root's profiles, the current one starred.
func profileTable(root string, states []nib.ProfileState, current string, inSession bool) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	global, _ := llmconfig.Resolve("")
	here, _ := llmconfig.Resolve(root)
	for _, p := range states {
		mark, state := " ", "ready"
		if p.Name == current {
			mark = "*"
		}
		// In a session the starred row is the running profile.
		switch {
		case p.Name == current && inSession:
			state = inUse(root, p, inSession)
		case inSession && projectLocked(global, here, p.Name):
			state = projectSetNote
		case !p.Ready:
			state = waiting(root, p, inSession)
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
	fields, err := words(args)
	switch {
	case err != nil:
		return err
	case len(fields) == 0:
		return s.listModels(sess)
	case len(fields) > 1:
		return errors.New(`usage: /login <profile>; a name with spaces goes in double quotes`)
	}
	name := fields[0]
	switch {
	case strings.TrimSpace(name) == "":
		return errors.New("an empty name is not a profile")
	case reserved(name):
		return fmt.Errorf("%q is not a name a profile can be set up under: rename the profile", name)
	case name != s.resolved.Profile && projectSet(s.root, name):
		return projectSetError(name)
	}
	r, err := nib.UseProfile(s.root, name)
	if err != nil {
		return err
	}
	// The switch is checked before any sign-in is saved.
	if err := s.keepsRunning(r); err != nil {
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
		return fmt.Errorf("%s takes an API key, which is not typed here: run `%s` in a terminal", name, otherTerminal(s.root, name))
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
	global, _ := llmconfig.Resolve("")
	here, _ := llmconfig.Resolve(s.root)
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
			choice.Description = inUse(s.root, p, true)
		case projectLocked(global, here, p.Name):
			choice.Description = projectSetNote
		case !p.Ready:
			choice.Description = waiting(s.root, p, true)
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
