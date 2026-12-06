package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/latebit-io/nib/kit/internal/filecap"
	"github.com/latebit-io/nib/kit/internal/httporigin"
)

// ProjectConfigName is the file naming a project's servers.
const ProjectConfigName = ".mcp.json"

// maxConfigBytes caps one config file.
const maxConfigBytes = 256 << 10

// Origin says who supplied a server definition.
type Origin string

const (
	// OriginUser is the person's own list, from the environment.
	OriginUser Origin = "user"
	// OriginPlugin is an installed plugin's config file.
	OriginPlugin Origin = "plugin"
	// OriginProject is the repository's [ProjectConfigName].
	OriginProject Origin = "project"
)

// Server defines a stdio program or Streamable HTTP endpoint.
type Server struct {
	// Name identifies the server and prefixes its tools' names.
	Name string
	// Command is the program to run, taken whole.
	Command string
	// Args are the program's arguments.
	Args []string
	// Env is added to the inherited environment.
	Env map[string]string
	// URL is an HTTP server's endpoint.
	URL string
	// Headers are sent with every request to an HTTP server.
	Headers map[string]string
	// ClientID is a pre-registered OAuth client for [Login].
	ClientID string
	// Origin says who supplied the definition.
	Origin Origin
	// Source is the file or environment variable it came from.
	Source string
	// Scope is the list the server is kept in.
	Scope Scope
}

// ErrUntrusted marks a [Refusal.Err] for an unapproved project server.
var ErrUntrusted = errors.New("this project's servers are not trusted")

// Refusal is a definition not started, and why.
type Refusal struct {
	Server Server
	Err    error
}

// Config is what [Discover] found: servers allowed and refused.
type Config struct {
	Servers []Server
	Refused []Refusal
}

// ConfigSource is one plugin's config file.
type ConfigSource struct {
	Plugin string // the plugin's manifest name
	ID     string // its store key, unique where the name is not
	Path   string
}

// DiscoverOptions says where [Discover] looks.
type DiscoverOptions struct {
	// ProjectDir is the directory whose [ProjectConfigName] is read.
	ProjectDir string
	// TrustProject lets the project's servers start.
	TrustProject bool
	// Trust, when set, lets an approved file's servers start.
	Trust *TrustStore
	// User are the person's own servers.
	User []Server
	// UserFile is the file holding the person's [Lists].
	UserFile string
	// Plugins are config files contributed by installed plugins.
	Plugins []ConfigSource
}

// Discover collects servers from the person, plugins and project.
func Discover(opts DiscoverOptions) (Config, error) {
	found := slices.Clone(opts.User)
	var refused []Refusal
	var errs []error
	if opts.UserFile != "" {
		servers, bad, err := readUser(opts.UserFile, opts.ProjectDir)
		errs = append(errs, err)
		found, refused = append(found, servers...), append(refused, bad...)
	}
	// Counts the plugins sharing each name.
	sharing := map[string]int{}
	for _, src := range opts.Plugins {
		sharing[src.Plugin]++
	}
	for _, src := range opts.Plugins {
		data, err := filecap.Read(src.Path, maxConfigBytes, "MCP config")
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("mcp: %w", err))
			continue
		}
		name := src.Plugin
		if sharing[name] > 1 && src.ID != "" {
			name = src.ID
		}
		servers, bad, err := parseConfig(data, src.Path, OriginPlugin, "", "plugin_"+name+"_")
		errs = append(errs, err)
		found, refused = append(found, servers...), append(refused, bad...)
	}
	trusted := opts.TrustProject
	if opts.ProjectDir != "" {
		project, err := readProject(opts.ProjectDir)
		errs = append(errs, err)
		if project.found {
			// Approval and parsing use the same bytes.
			if !trusted && opts.Trust != nil {
				trusted, err = opts.Trust.approved(project)
				errs = append(errs, err)
			}
			servers, bad, err := parseConfig(project.data, project.path, OriginProject, ScopeProject, "")
			errs = append(errs, err)
			found, refused = append(found, servers...), append(refused, bad...)
		}
	}
	return admit(found, refused, trusted), errors.Join(errs...)
}

// admit splits found into startable servers and refusals.
func admit(found []Server, refused []Refusal, trustProject bool) Config {
	cfg := Config{Refused: refused}
	taken := map[string]Origin{}
	for _, s := range found {
		if err := refusal(s, taken, trustProject); err != nil {
			cfg.Refused = append(cfg.Refused, Refusal{Server: s, Err: err})
			continue
		}
		taken[s.Name] = s.Origin
		cfg.Servers = append(cfg.Servers, s)
	}
	slices.SortFunc(cfg.Servers, func(a, b Server) int { return strings.Compare(a.Name, b.Name) })
	return cfg
}

// Target is the server's endpoint, or its command line.
func (s Server) Target() string {
	if s.URL != "" {
		return s.URL
	}
	return strings.TrimSpace(s.Command + " " + strings.Join(s.Args, " "))
}

// refusal returns why s may not start, or nil.
func refusal(s Server, taken map[string]Origin, trustProject bool) error {
	switch {
	case s.URL != "" && s.Command != "":
		return errors.New("has both a command and a url")
	case s.URL != "":
		if _, err := httporigin.Page(s.URL); err != nil {
			return err
		}
	case strings.TrimSpace(s.Command) == "":
		return errors.New("no command")
	}
	if key := deniedEnvKey(s.Env); key != "" {
		return fmt.Errorf("sets %s, which changes what code the server loads", key)
	}
	if s.Origin == OriginProject && !trustProject {
		return ErrUntrusted
	}
	if origin, ok := taken[s.Name]; ok {
		return fmt.Errorf("the name is already used by a %s server", origin)
	}
	return nil
}

// definition is one entry of a config file.
type definition struct {
	Type    string            `json:"type,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	OAuth   struct {
		ClientID string `json:"clientId"`
	} `json:"oauth,omitzero"`
}

// parseConfig parses config bytes into servers and refusals.
func parseConfig(data []byte, path string, origin Origin, scope Scope, prefix string) ([]Server, []Refusal, error) {
	var file struct {
		Servers map[string]definition `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, nil, fmt.Errorf("mcp: %s: %w", path, err)
	}
	var servers []Server
	var refused []Refusal
	// Servers are parsed in sorted name order.
	for _, name := range slices.Sorted(maps.Keys(file.Servers)) {
		def := file.Servers[name]
		s := Server{
			Name: prefix + name, Command: def.Command, Args: def.Args, Env: def.Env,
			URL: def.URL, ClientID: def.OAuth.ClientID, Origin: origin, Source: path, Scope: scope,
		}
		var err error
		if s.Headers, err = expandHeaders(def.Headers, origin); err == nil {
			err = transport(def)
		}
		if err != nil {
			refused = append(refused, Refusal{Server: s, Err: err})
			continue
		}
		servers = append(servers, s)
	}
	return servers, refused, nil
}

// NewServer makes the server a command line names.
func NewServer(name, kind, target string, args []string) (Server, error) {
	isURL := strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "http://")
	if kind == "" && isURL {
		kind = "http"
	}
	switch err := transport(definition{Type: kind}); {
	case err != nil:
		return Server{}, fmt.Errorf("mcp: server %s: %w", name, err)
	case kind == "" || kind == "stdio":
		return Server{Name: name, Command: target, Args: args}, nil
	case !isURL || len(args) > 0:
		return Server{}, fmt.Errorf("mcp: server %s: an http server is one URL", name)
	}
	return Server{Name: name, URL: target}, nil
}

// transport checks the definition names a supported transport.
func transport(def definition) error {
	switch def.Type {
	case "", "stdio", "http", "streamable-http", "streamableHttp":
		return nil
	case "sse":
		return errors.New("the HTTP+SSE transport is deprecated and not supported; use the server's Streamable HTTP endpoint")
	}
	return fmt.Errorf("unknown transport type %q", def.Type)
}

// expandHeaders fills ${NAME} references, refused in a project's file.
func expandHeaders(headers map[string]string, origin Origin) (map[string]string, error) {
	if key := httporigin.ReadsEnv(headers); key != "" && origin == OriginProject {
		return nil, fmt.Errorf("header %s reads the environment, which a project's file may not do", key)
	}
	return httporigin.ExpandHeaders(headers)
}

// ParseSpec parses the person's semicolon-separated server list.
func ParseSpec(spec, source string) ([]Server, error) {
	var servers []Server
	var errs []error
	for entry := range strings.SplitSeq(spec, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, command, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(name) == "" || strings.TrimSpace(command) == "" {
			errs = append(errs, fmt.Errorf("mcp: %s: entry %q is not name=command", source, entry))
			continue
		}
		name, command = strings.TrimSpace(name), strings.TrimSpace(command)
		if strings.HasPrefix(command, "https://") || strings.HasPrefix(command, "http://") {
			servers = append(servers, Server{Name: name, URL: command, Origin: OriginUser, Source: source})
			continue
		}
		// Spaces split the command from its arguments.
		fields := strings.Fields(command)
		servers = append(servers, Server{
			Name: name, Command: fields[0], Args: fields[1:],
			Origin: OriginUser, Source: source,
		})
	}
	return servers, errors.Join(errs...)
}

// deniedEnv are code-loading variables a definition may not set.
var deniedEnv = []string{
	"PATH", "NODE_OPTIONS", "NODE_PATH", "PYTHONPATH", "PYTHONHOME", "PYTHONSTARTUP",
	"RUBYOPT", "RUBYLIB", "PERL5OPT", "PERL5LIB", "CLASSPATH", "JAVA_TOOL_OPTIONS",
	"BASH_ENV", "ENV", "GOFLAGS",
}

// deniedEnvPrefixes cover the dynamic loader's whole family of variables.
var deniedEnvPrefixes = []string{"LD_", "DYLD_"}

// deniedEnvKey returns env's first denied key, sorted, or "".
func deniedEnvKey(env map[string]string) string {
	for _, key := range slices.Sorted(maps.Keys(env)) {
		// Windows matches variable names without regard to case.
		upper := strings.ToUpper(key)
		if slices.Contains(deniedEnv, upper) {
			return key
		}
		for _, prefix := range deniedEnvPrefixes {
			if strings.HasPrefix(upper, prefix) {
				return key
			}
		}
	}
	return ""
}
