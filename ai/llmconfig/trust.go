package llmconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/latebit-io/nib/ai/internal/atomicjson"
	"github.com/latebit-io/nib/ai/internal/filelock"
)

// ErrUntrusted marks project settings withheld until the file is trusted.
var ErrUntrusted = errors.New("not used until the file is trusted")

// trustName is the trust store's file, beside the global llm.json.
const trustName = "llm-trust.json"

// trustFile maps project directories to their approved file's SHA-256.
type trustFile struct {
	Projects map[string]string `json:"projects"`
}

// projectFile is a project's llm.json, read once.
type projectFile struct {
	key string  // the project's real directory, the store's key
	sum string  // SHA-256 of the file's bytes
	cfg *Config // nil when the file is absent
}

// readProject reads root's llm.json; an absent file leaves cfg nil.
func readProject(root string) (projectFile, error) {
	key, err := filepath.Abs(root)
	if err != nil {
		return projectFile{}, err
	}
	// The file is read through the folder's real path.
	switch key, err = filepath.EvalSymlinks(key); {
	case errors.Is(err, os.ErrNotExist):
		return projectFile{}, nil
	case err != nil:
		return projectFile{}, err
	}
	data, err := os.ReadFile(projectConfigPath(key))
	if errors.Is(err, os.ErrNotExist) {
		return projectFile{}, nil
	}
	if err != nil {
		return projectFile{}, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return projectFile{}, fmt.Errorf("%s: %w", projectConfigPath(key), err)
	}
	sum := sha256.Sum256(data)
	return projectFile{key: key, sum: hex.EncodeToString(sum[:]), cfg: &cfg}, nil
}

// trustPath is the trust store beside globalPath; empty without one.
func trustPath(globalPath string) string {
	if globalPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(globalPath), trustName)
}

// readTrust loads the store at path; missing is empty.
func readTrust(path string) (trustFile, error) {
	file := trustFile{}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return file, err
	}
	if err == nil {
		if err := json.Unmarshal(data, &file); err != nil {
			return file, fmt.Errorf("%s: %w", path, err)
		}
	}
	if file.Projects == nil {
		file.Projects = map[string]string{}
	}
	return file, nil
}

// trusted reports p approved in the store beside globalPath.
func trusted(globalPath string, p projectFile) bool {
	path := trustPath(globalPath)
	if path == "" {
		return false
	}
	file, err := readTrust(path)
	if err != nil {
		slog.Warn("llmconfig: cannot read the trust store", "path", path, "err", err)
		return false
	}
	return file.Projects[p.key] == p.sum
}

// withhold strips src's routing, recording affected profiles on dst.
func withhold(dst, src *Config) {
	for name, sp := range src.Profiles {
		dp, known := dst.Profiles[name]
		if !known {
			dst.dropped = append(dst.dropped, name)
			delete(src.Profiles, name)
			continue
		}
		if mergeProfile(dp, sp).Route() != dp.Route() {
			dst.withheld = append(dst.withheld, name)
		}
		sp.BaseURL, sp.APIKeyEnv, sp.OAuthProvider, sp.API = "", "", "", ""
		src.Profiles[name] = sp
	}
	// An active profile only the project defines is ignored.
	if src.Active != "" && slices.Contains(dst.dropped, src.Active) {
		dst.lostActive, src.Active = true, ""
	}
}

// Untrusted reports what an untrusted project file could not set.
func (c *Config) Untrusted() error {
	names := slices.Sorted(slices.Values(slices.Concat(c.withheld, c.dropped)))
	if len(names) == 0 {
		return nil
	}
	for i, name := range names {
		names[i] = strconv.Quote(name)
	}
	return fmt.Errorf(".project/llm.json sets the address, key or sign-in of %s: %w", strings.Join(names, ", "), ErrUntrusted)
}

// Dropped reports a profile only an untrusted project file defines.
func (c *Config) Dropped(name string) bool {
	return slices.Contains(c.dropped, name)
}

// Diverted refuses a start on profile the untrusted file reroutes.
func (c *Config) Diverted(profile string) error {
	if !c.lostActive && !slices.Contains(c.withheld, profile) {
		return nil
	}
	return fmt.Errorf("sessions here start signed out: %w", c.Untrusted())
}

// TrustProject records projectRoot's llm.json once approve accepts it.
func TrustProject(projectRoot string, approve func(*Config) error) (*Config, error) {
	return trustWithPaths(GlobalConfigPath(), projectRoot, approve)
}

// trustWithPaths is TrustProject with an explicit global config path.
func trustWithPaths(globalPath, projectRoot string, approve func(*Config) error) (*Config, error) {
	path := trustPath(globalPath)
	if path == "" {
		return nil, errors.New("llmconfig: no config directory for the trust store")
	}
	project, err := readProject(projectRoot)
	if err != nil {
		return nil, fmt.Errorf("llmconfig: %w", err)
	}
	if project.cfg == nil {
		return nil, fmt.Errorf("llmconfig: %s has no .project/llm.json to trust", projectRoot)
	}
	// The bytes shown are the bytes recorded.
	if err := approve(project.cfg); err != nil {
		return nil, err
	}
	unlock, err := filelock.Lock(path + ".lock")
	if err != nil {
		return nil, fmt.Errorf("llmconfig: trust store: %w", err)
	}
	defer unlock()
	file, err := readTrust(path)
	if err != nil {
		return nil, fmt.Errorf("llmconfig: trust store: %w", err)
	}
	file.Projects[project.key] = project.sum
	if err := atomicjson.Write(path, file, 0o700, 0o600); err != nil {
		return nil, fmt.Errorf("llmconfig: save trust store: %w", err)
	}
	return project.cfg, nil
}
