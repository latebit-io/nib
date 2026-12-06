package loader

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	kitcmd "github.com/latebit-io/nib/kit/command"
	"github.com/latebit-io/nib/kit/frontmatter"
	"github.com/latebit-io/nib/kit/internal/filecap"
	"github.com/latebit-io/nib/kit/toolperm"
)

// maxCommandFileBytes caps the bytes read from a command file.
const maxCommandFileBytes = 1 << 20 // 1 MiB

// commandMeta is a command file's frontmatter, every field optional.
type commandMeta struct {
	Name            string                 `yaml:"name"`
	Aliases         []string               `yaml:"aliases"`
	OptionalAliases []string               `yaml:"optional-aliases"`
	Description     string                 `yaml:"description"`
	AllowedTools    frontmatter.StringList `yaml:"allowed-tools"`
	DisallowedTools frontmatter.StringList `yaml:"disallowed-tools"`
}

// MarkdownCommand is a [kit/command.PromptCommand] read from a markdown file.
type MarkdownCommand struct {
	def      kitcmd.Definition
	template string
}

// Definition returns the command's name, aliases, description and source.
func (m *MarkdownCommand) Definition() kitcmd.Definition { return m.def }

// Render substitutes args into the template body.
func (m *MarkdownCommand) Render(args string) (string, error) {
	return Substitute(m.template, args), nil
}

// Compile-time check that MarkdownCommand satisfies PromptCommand.
var _ kitcmd.PromptCommand = (*MarkdownCommand)(nil)

// Parse reads one markdown command file into a MarkdownCommand.
func Parse(path string, kind kitcmd.SourceKind) (*MarkdownCommand, error) {
	// Reads at most maxCommandFileBytes; the caller checks untrusted paths.
	data, err := filecap.Read(path, maxCommandFileBytes, "command")
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var fm commandMeta
	body, err := frontmatter.Split(data, &fm)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	name := strings.TrimSpace(fm.Name)
	if name == "" {
		// Filename fallback. e.g. ".nib/commands/review.md" → "review".
		name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	name = strings.ToLower(name)

	if !kitcmd.ValidName(name) {
		return nil, fmt.Errorf("parse %s: invalid command name %q (must match [a-zA-Z0-9_-]+)", path, name)
	}

	// Malformed tool-permission grants fail the load.
	if _, err := toolperm.ParseField([]string(fm.AllowedTools)); err != nil {
		return nil, fmt.Errorf("parse %s: invalid allowed-tools: %w", path, err)
	}
	if _, err := toolperm.ParseField([]string(fm.DisallowedTools)); err != nil {
		return nil, fmt.Errorf("parse %s: invalid disallowed-tools: %w", path, err)
	}

	return &MarkdownCommand{
		def: kitcmd.Definition{
			Name:            name,
			Aliases:         fm.Aliases,
			OptionalAliases: fm.OptionalAliases,
			Description:     strings.TrimSpace(fm.Description),
			AllowedTools:    []string(fm.AllowedTools),
			DisallowedTools: []string(fm.DisallowedTools),
			Source: kitcmd.Source{
				Kind: kind,
				Path: path,
			},
		},
		template: body,
	}, nil
}

// LoadDir parses every *.md file in root, without subdirectories.
func LoadDir(root string, kind kitcmd.SourceKind) ([]kitcmd.Command, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read commands dir %s: %w", root, err)
	}

	var cmds []kitcmd.Command
	var errs []error
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if filepath.Ext(e.Name()) != ".md" {
			continue
		}
		path := filepath.Join(root, e.Name())
		cmd, perr := Parse(path, kind)
		if perr != nil {
			errs = append(errs, perr)
			continue
		}
		cmds = append(cmds, cmd)
	}
	return cmds, errors.Join(errs...)
}
