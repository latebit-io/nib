package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/latebit-io/nib/kit/internal/atomicfile"
	"github.com/latebit-io/nib/kit/internal/filecap"
	"github.com/latebit-io/nib/kit/internal/filelock"
	"github.com/latebit-io/nib/kit/internal/userconfig"
)

// UserConfigName is the file of the person's own server lists, in nib's
// directory: one for every project, and one for each project by itself.
const UserConfigName = "mcp.json"

// Scope names a list a server is kept in, as Claude Code names them.
type Scope string

const (
	// ScopeLocal is the person's list for one project, kept outside it.
	ScopeLocal Scope = "local"
	// ScopeUser is the person's list for every project.
	ScopeUser Scope = "user"
	// ScopeProject is the project's own [ProjectConfigName].
	ScopeProject Scope = "project"
)

// scopes are every list, in the order a name is looked for.
var scopes = []Scope{ScopeLocal, ScopeUser, ScopeProject}

// DefaultUserConfigPath returns where the person's own lists are kept.
func DefaultUserConfigPath() (string, error) { return userconfig.Path(UserConfigName) }

// Lists are the server lists a person can change.
type Lists struct {
	// UserFile holds the person's own lists ([DefaultUserConfigPath]).
	UserFile string
	// ProjectDir is the project the local and project lists belong to.
	ProjectDir string
}

// Add keeps s in the list scope names and returns the file written. A
// server a session would refuse, or a name the list has, is an error.
func (l Lists) Add(scope Scope, s Server) (string, error) {
	// The name becomes part of its tools' names.
	if s.Name == "" || sanitize(s.Name) != s.Name {
		return "", fmt.Errorf("mcp: server name %q: use letters, digits, - and _", s.Name)
	}
	def := definition{Type: "stdio", Command: s.Command, Args: s.Args, Env: s.Env, URL: s.URL, Headers: s.Headers}
	def.OAuth.ClientID = s.ClientID
	if s.URL != "" {
		def.Type = "http"
	}
	s.Origin = OriginUser
	if scope == ScopeProject {
		s.Origin = OriginProject
	}
	// The checks a session makes, made now: what it would refuse is not kept.
	err := refusal(s, nil, true)
	if err == nil {
		_, err = expandHeaders(s.Headers, s.Origin)
	}
	if err != nil {
		return "", fmt.Errorf("mcp: server %s: %w", s.Name, err)
	}
	return l.edit(scope, func(servers map[string]any) error {
		if _, ok := servers[s.Name]; ok {
			return fmt.Errorf("mcp: %s is already in the %s list; remove it first", s.Name, scope)
		}
		servers[s.Name] = def
		return nil
	})
}

// Remove takes the server called name out of the list scope names, or,
// with no scope, out of the one list that has it. It returns that list.
func (l Lists) Remove(scope Scope, name string) (Scope, error) {
	if scope == "" {
		var in []string
		for _, sc := range scopes {
			_, servers, _, err := l.load(sc)
			if err != nil {
				return "", err
			}
			if _, ok := servers[name]; ok {
				scope = sc
				in = append(in, string(sc))
			}
		}
		if len(in) > 1 {
			return "", fmt.Errorf("mcp: %s is in the %s lists; say which", name, strings.Join(in, " and "))
		}
		if scope == "" {
			return "", fmt.Errorf("mcp: no list has a server called %s", name)
		}
	}
	_, err := l.edit(scope, func(servers map[string]any) error {
		if _, ok := servers[name]; !ok {
			return fmt.Errorf("mcp: the %s list has no server called %s", scope, name)
		}
		delete(servers, name)
		return nil
	})
	return scope, err
}

// edit changes one list under the file's lock and writes the file back,
// keeping what else it holds. It returns the file's path.
func (l Lists) edit(scope Scope, change func(servers map[string]any) error) (string, error) {
	path, _, err := l.locate(scope)
	if err != nil {
		return "", err
	}
	// The project's file is not locked: a lock file would sit in the repository.
	if scope != ScopeProject {
		unlock, err := filelock.Lock(path + ".lock")
		if err != nil {
			return "", fmt.Errorf("mcp: lock %s: %w", path, err)
		}
		defer unlock()
	}
	doc, servers, perm, err := l.load(scope)
	if err != nil {
		return "", err
	}
	if err := change(servers); err != nil {
		return "", err
	}
	// Written as a person would: & and < in a command stay themselves.
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return "", fmt.Errorf("mcp: %s: %w", path, err)
	}
	// A file over the size that is read would lose every server in it.
	if data.Len() > maxConfigBytes {
		return "", fmt.Errorf("mcp: %s would be over %d bytes; nothing was changed", path, maxConfigBytes)
	}
	if err := atomicfile.Write(path, data.Bytes(), 0o700, perm); err != nil {
		return "", fmt.Errorf("mcp: write %s: %w", path, err)
	}
	return path, nil
}

// locate returns the file of a scope's list and the keys that lead to
// the object holding its "mcpServers".
func (l Lists) locate(scope Scope) (path string, keys []string, err error) {
	if scope == ScopeUser {
		return l.UserFile, nil, nil
	}
	dir, err := projectKey(l.ProjectDir)
	switch {
	case err != nil:
		return "", nil, err
	case scope == ScopeLocal:
		return l.UserFile, []string{"projects", dir}, nil
	case scope == ScopeProject:
		return filepath.Join(dir, ProjectConfigName), nil, nil
	}
	return "", nil, fmt.Errorf("mcp: unknown scope %q (local, user or project)", scope)
}

// load reads a scope's file into doc and returns its servers, a map
// inside doc that is made when absent. perm is the mode to write with:
// private for the person's file, the project's own for the project's.
func (l Lists) load(scope Scope) (doc, servers map[string]any, perm os.FileMode, err error) {
	path, keys, err := l.locate(scope)
	if err != nil {
		return nil, nil, 0, err
	}
	perm = 0o600
	if scope == ScopeProject {
		perm = 0o644
	}
	doc = map[string]any{}
	data, err := filecap.Read(path, maxConfigBytes, "MCP config")
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, nil, 0, fmt.Errorf("mcp: %w", err)
	default:
		// Numbers are kept as written: this file is only passed through.
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return nil, nil, 0, fmt.Errorf("mcp: %s: %w", path, err)
		}
		if doc == nil {
			doc = map[string]any{}
		}
		// The project's file keeps its mode; the person's is made private.
		if info, err := os.Stat(path); err == nil && scope == ScopeProject {
			perm = info.Mode().Perm()
		}
	}
	at := doc
	for _, key := range append(keys, "mcpServers") {
		next, ok := at[key].(map[string]any)
		if !ok {
			if at[key] != nil {
				return nil, nil, 0, fmt.Errorf("mcp: %s: %q is not an object", path, key)
			}
			next = map[string]any{}
			at[key] = next
		}
		at = next
	}
	return doc, at, perm, nil
}

// readUser reads the person's own lists: the one for projectDir, which
// wins a name, then the one for every project.
func readUser(path, projectDir string) ([]Server, []Refusal, error) {
	data, err := filecap.Read(path, maxConfigBytes, "MCP config")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("mcp: %w", err)
	}
	var file struct {
		Projects map[string]json.RawMessage `json:"projects"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, nil, fmt.Errorf("mcp: %s: %w", path, err)
	}
	var servers []Server
	var refused []Refusal
	read := func(data []byte, scope Scope) error {
		found, bad, err := parseConfig(data, path, OriginUser, scope, "")
		// A name the project's own list has is that list's: not a clash.
		found = slices.DeleteFunc(found, func(s Server) bool {
			return slices.ContainsFunc(servers, func(have Server) bool { return have.Name == s.Name })
		})
		servers, refused = append(servers, found...), append(refused, bad...)
		return err
	}
	var errs []error
	if projectDir != "" {
		key, err := projectKey(projectDir)
		errs = append(errs, err)
		if local := file.Projects[key]; err == nil && len(local) > 0 {
			errs = append(errs, read(local, ScopeLocal))
		}
	}
	errs = append(errs, read(data, ScopeUser))
	return servers, refused, errors.Join(errs...)
}
