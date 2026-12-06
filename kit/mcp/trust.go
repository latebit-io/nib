package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/latebit-io/nib/kit/internal/atomicfile"
	"github.com/latebit-io/nib/kit/internal/filecap"
	"github.com/latebit-io/nib/kit/internal/userconfig"
)

// TrustStore remembers which projects' server lists the person approved.
type TrustStore struct {
	path string
}

// trustFile maps project directories to their approved config's SHA-256.
type trustFile struct {
	Projects map[string]string `json:"projects"`
}

// OpenTrustStore returns the store kept at path.
func OpenTrustStore(path string) *TrustStore {
	return &TrustStore{path: path}
}

// DefaultTrustPath locates the store in the user's config directory.
func DefaultTrustPath() (string, error) {
	path, err := userconfig.Path("mcp-trust.json")
	if err != nil {
		return "", fmt.Errorf("mcp: %w", err)
	}
	return path, nil
}

// Trusted reports whether projectDir's current config file is approved.
func (t *TrustStore) Trusted(projectDir string) (bool, error) {
	project, err := readProject(projectDir)
	if err != nil || !project.found {
		return false, err
	}
	return t.approved(project)
}

// approved reports whether the store holds project's content hash.
func (t *TrustStore) approved(project projectFile) (bool, error) {
	file, err := t.read()
	if err != nil {
		return false, err
	}
	return file.Projects[project.key] == project.sum, nil
}

// Approve records projectDir's current config file as approved.
func (t *TrustStore) Approve(projectDir string) (Config, error) {
	project, err := readProject(projectDir)
	if err != nil {
		return Config{}, err
	}
	if !project.found {
		return Config{}, fmt.Errorf("mcp: %s has no %s to trust", projectDir, ProjectConfigName)
	}
	// Parses the approved bytes before anything is recorded.
	servers, refused, err := parseConfig(project.data, project.path, OriginProject, ScopeProject, "")
	if err != nil {
		return Config{}, err
	}
	file, err := t.read()
	if err != nil {
		return Config{}, err
	}
	file.Projects[project.key] = project.sum
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return Config{}, err
	}
	if err := atomicfile.Write(t.path, data, 0o700, 0o600); err != nil {
		return Config{}, fmt.Errorf("mcp: save trust store: %w", err)
	}
	return admit(servers, refused, true), nil
}

// read loads the store; a missing file is empty.
func (t *TrustStore) read() (trustFile, error) {
	file := trustFile{}
	if _, err := filecap.ReadJSON(t.path, maxConfigBytes, "MCP trust store", &file); err != nil {
		return file, fmt.Errorf("mcp: %w", err)
	}
	if file.Projects == nil {
		file.Projects = map[string]string{}
	}
	return file, nil
}

// projectFile is a project's config file, read once.
type projectFile struct {
	found bool
	path  string
	key   string // the project's real directory, the store's key
	sum   string // SHA-256 of data
	data  []byte
}

// projectKey returns the project's absolute directory, symlinks resolved.
func projectKey(projectDir string) (string, error) {
	abs, err := filepath.Abs(projectDir)
	if err != nil {
		return "", fmt.Errorf("mcp: %w", err)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	return abs, nil
}

// readProject reads projectDir's config file; none leaves found false.
func readProject(projectDir string) (projectFile, error) {
	abs, err := projectKey(projectDir)
	if err != nil {
		return projectFile{}, err
	}
	project := projectFile{path: filepath.Join(abs, ProjectConfigName), key: abs}
	data, err := filecap.Read(project.path, maxConfigBytes, "MCP config")
	if errors.Is(err, fs.ErrNotExist) {
		return project, nil
	}
	if err != nil {
		return project, fmt.Errorf("mcp: %w", err)
	}
	hash := sha256.Sum256(data)
	project.found, project.data, project.sum = true, data, hex.EncodeToString(hash[:])
	return project, nil
}
