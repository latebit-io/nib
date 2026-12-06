// Package a2a connects nib to other agents over Agent2Agent.
package a2a

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/kit/internal/filecap"
	"github.com/latebit-io/nib/kit/internal/httporigin"
	"github.com/latebit-io/nib/kit/internal/userconfig"
)

// EnvKey names the environment variable with the agent list.
const EnvKey = brand.EnvPrefix + "A2A"

// ToolNamePrefix starts the name of every remote agent's tool.
const ToolNamePrefix = "a2a__"

// maxConfigBytes caps the config file's size.
const maxConfigBytes = 256 << 10

// maxToolName is the longest tool name the providers accept.
const maxToolName = 64

// Agent is one remote agent the person named.
type Agent struct {
	// Name is the person's name for the agent.
	Name string
	// URL is the agent's address or its card's.
	URL string
	// Headers accompany every request to the agent's origin only.
	Headers map[string]string
	// Source is the file or variable the definition came from.
	Source string
}

// Refusal is an agent left out, and why.
type Refusal struct {
	Agent Agent
	Err   error
}

// Config is the person's agent list.
type Config struct {
	// Agents may be connected to.
	Agents []Agent
	// Refused could not be used, each with its reason.
	Refused []Refusal
}

// DefaultConfigPath returns the agent list's path under user config.
func DefaultConfigPath() (string, error) {
	return configFile("a2a.json")
}

// configFile is name in nib's user config directory.
func configFile(name string) (string, error) {
	path, err := userconfig.Path(name)
	if err != nil {
		return "", fmt.Errorf("a2a: %w", err)
	}
	return path, nil
}

// LoadConfig reads the agent list at path, then env.
func LoadConfig(path, env string) (Config, error) {
	byName := map[string]Agent{}
	add := func(l list, source string) {
		for name, def := range l.Agents {
			byName[name] = Agent{Name: name, URL: def.URL, Headers: def.Headers, Source: source}
		}
	}
	// A list that failed to decode is not used.
	var errs []error
	if path != "" {
		var file list
		if _, err := filecap.ReadJSON(path, maxConfigBytes, "A2A config", &file); err != nil {
			errs = append(errs, fmt.Errorf("a2a: %w", err))
		} else {
			add(file, path)
		}
	}
	if env != "" {
		var fromEnv list
		if err := json.Unmarshal([]byte(env), &fromEnv); err != nil {
			errs = append(errs, fmt.Errorf("a2a: %s: %w", EnvKey, err))
		} else {
			add(fromEnv, EnvKey)
		}
	}
	var cfg Config
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		a := byName[name]
		var err error
		if a.Headers, err = httporigin.ExpandHeaders(a.Headers); err == nil {
			err = check(a)
		}
		if err != nil {
			cfg.Refused = append(cfg.Refused, Refusal{Agent: a, Err: err})
			continue
		}
		cfg.Agents = append(cfg.Agents, a)
	}
	return cfg, errors.Join(errs...)
}

// list is the config file's and [EnvKey] value's shape.
type list struct {
	Agents map[string]struct {
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	} `json:"agents"`
}

// validName matches a tool name's part after the prefix.
var validName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// check returns why a is unusable, or nil.
func check(a Agent) error {
	switch {
	case !validName.MatchString(a.Name):
		return errors.New("a name holds only letters, digits, _ and -")
	case len(ToolNamePrefix+a.Name) > maxToolName:
		return fmt.Errorf("the name is longer than %d characters", maxToolName-len(ToolNamePrefix))
	case a.URL == "":
		return errors.New("no url")
	}
	_, err := httporigin.Page(a.URL)
	return err
}
