package skill

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/latebit-io/nib/kit/frontmatter"
	"github.com/latebit-io/nib/kit/internal/filecap"
	"github.com/latebit-io/nib/kit/toolperm"
)

// skillFile is the conventional filename inside each skill directory.
const skillFile = "SKILL.md"

// maxSkillFileBytes caps how much of a SKILL.md is read.
const maxSkillFileBytes = 1 << 20 // 1 MiB

// meta is the YAML frontmatter schema of a SKILL.md.
type meta struct {
	Name            string                 `yaml:"name"`
	Description     string                 `yaml:"description"`
	AllowedTools    frontmatter.StringList `yaml:"allowed-tools"`
	DisallowedTools frontmatter.StringList `yaml:"disallowed-tools"`
	Context         string                 `yaml:"context"`
	Agent           string                 `yaml:"agent"`
}

// validNameChars reports whether name has only skill-name characters.
func validNameChars(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z',
			r >= '0' && r <= '9',
			r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// Load parses every <root>/<name>/SKILL.md into skills marked source.
func Load(root string, source Source) ([]Skill, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read skills dir %s: %w", root, err)
	}

	var skills []Skill
	var errs []error
	for _, e := range entries {
		entry := filepath.Join(root, e.Name())
		isDir := e.IsDir()
		// A linked skill is followed, keeping the link's name.
		if e.Type()&fs.ModeSymlink != 0 {
			info, statErr := os.Stat(entry)
			if statErr != nil {
				errs = append(errs, fmt.Errorf("skill link %s: %w", entry, statErr))
				continue
			}
			isDir = info.IsDir()
		}
		if !isDir {
			continue
		}
		path := filepath.Join(entry, skillFile)
		if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		s, perr := parse(path, e.Name(), source)
		if perr != nil {
			errs = append(errs, perr)
			continue
		}
		skills = append(skills, s)
	}
	return skills, errors.Join(errs...)
}

// parse reads one SKILL.md into a Skill.
func parse(path, dirName string, source Source) (Skill, error) {
	// path is read up to maxSkillFileBytes.
	data, err := filecap.Read(path, maxSkillFileBytes, "skill")
	if err != nil {
		return Skill{}, fmt.Errorf("read %s: %w", path, err)
	}
	var m meta
	body, err := frontmatter.Split(data, &m)
	if err != nil {
		return Skill{}, fmt.Errorf("parse %s: %w", path, err)
	}

	name := strings.ToLower(strings.TrimSpace(m.Name))
	if name == "" {
		name = strings.ToLower(strings.TrimSpace(dirName))
	}
	if !validNameChars(name) {
		return Skill{}, fmt.Errorf("parse %s: invalid skill name %q (must match [a-z0-9_-]+)", path, name)
	}

	desc := strings.TrimSpace(m.Description)
	if desc == "" {
		return Skill{}, fmt.Errorf("parse %s: skill %q has no description (the model needs one to select it)", path, name)
	}

	// Malformed tool grants fail the load.
	if _, err := toolperm.ParseField([]string(m.AllowedTools)); err != nil {
		return Skill{}, fmt.Errorf("parse %s: invalid allowed-tools: %w", path, err)
	}
	if _, err := toolperm.ParseField([]string(m.DisallowedTools)); err != nil {
		return Skill{}, fmt.Errorf("parse %s: invalid disallowed-tools: %w", path, err)
	}

	ctxMode := strings.ToLower(strings.TrimSpace(m.Context))
	if ctxMode != "" && ctxMode != "fork" {
		return Skill{}, fmt.Errorf("parse %s: invalid context %q (fork or empty)", path, m.Context)
	}
	// A skill that sets `agent:` is rejected.
	if strings.TrimSpace(m.Agent) != "" {
		return Skill{}, fmt.Errorf("parse %s: skill %q sets agent:%q — agent references are not yet supported (omit it)", path, name, m.Agent)
	}

	dir, err := realDir(filepath.Dir(path))
	if err != nil {
		return Skill{}, fmt.Errorf("resolve %s: %w", path, err)
	}

	return Skill{
		Name:            name,
		Description:     desc,
		Body:            strings.TrimSpace(body),
		AllowedTools:    []string(m.AllowedTools),
		DisallowedTools: []string(m.DisallowedTools),
		Context:         ctxMode,
		Agent:           strings.TrimSpace(m.Agent),
		Path:            path,
		Dir:             dir,
		Source:          source,
	}, nil
}
