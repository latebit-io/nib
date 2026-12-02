package nib

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/latebit-io/nib/kit/frontmatter"
	"github.com/latebit-io/nib/kit/internal/filecap"
	"github.com/latebit-io/nib/kit/pluginstore"
)

// OutputStyle is instructions a plugin offers for how the agent answers:
// when in use, they are part of the system prompt.
type OutputStyle struct {
	// Name is what the style is chosen by.
	Name string
	// Description says what it does to answers.
	Description string
	// Forced is set for a trusted plugin's style that asks to be in use
	// whenever its plugin is on.
	Forced bool
	// InUse is set for the one the session answers in.
	InUse bool

	text string
}

// maxStyleBytes caps one output style: it rides in every request.
const maxStyleBytes = 64 << 10

// loadStyles reads the output styles of the plugins that are on. A style
// asks to be forced only on a trusted plugin's word: an untrusted one
// must not put text in the prompt by being installed.
func loadStyles(plugins installed) ([]OutputStyle, []error) {
	var styles []OutputStyle
	var errs []error
	for _, p := range plugins.active {
		entries, err := os.ReadDir(p.OutputStylesDir)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("plugin %s: output styles: %w", p.ID, err))
			}
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			data, err := filecap.Read(filepath.Join(p.OutputStylesDir, e.Name()), maxStyleBytes, "output style")
			if err != nil {
				errs = append(errs, fmt.Errorf("plugin %s: %w", p.ID, err))
				continue
			}
			var meta pluginstore.StyleMeta
			body, err := frontmatter.Split(data, &meta)
			if err != nil || meta.Name == "" {
				errs = append(errs, fmt.Errorf("plugin %s: output style %s is not usable", p.ID, e.Name()))
				continue
			}
			styles = append(styles, OutputStyle{
				Name: meta.Name, Description: meta.Description, Forced: meta.Forced && p.Trusted, text: strings.TrimSpace(body),
			})
		}
	}
	return styles, errs
}

// OutputStyles lists the styles the session could answer in, the one in
// use marked.
func (a *Assembly) OutputStyles() []OutputStyle {
	out := slices.Clone(a.styles)
	if i := a.styleInUse(); i >= 0 {
		out[i].InUse = true
	}
	return out
}

// SetOutputStyle chooses the style the session answers in, by name; ""
// chooses none. A forced style stays in use whatever is chosen. The
// system prompt changes, so the host gives the session a new agent.
func (a *Assembly) SetOutputStyle(name string) error {
	if name != "" && !slices.ContainsFunc(a.styles, func(s OutputStyle) bool { return s.Name == name }) {
		return fmt.Errorf("no output style %q", name)
	}
	a.style = name
	a.compose()
	return nil
}

// styleInUse is the index of the style in use: the first forced one, as
// Claude Code has it, else the one chosen; -1 for none.
func (a *Assembly) styleInUse() int {
	if i := slices.IndexFunc(a.styles, func(s OutputStyle) bool { return s.Forced }); i >= 0 {
		return i
	}
	if a.style == "" {
		return -1
	}
	return slices.IndexFunc(a.styles, func(s OutputStyle) bool { return s.Name == a.style })
}

// stylePrompt is the part of the system prompt the style in use adds.
func (a *Assembly) stylePrompt() string {
	i := a.styleInUse()
	if i < 0 {
		return ""
	}
	return "## Output style: " + a.styles[i].Name + "\n\n" + a.styles[i].text
}
