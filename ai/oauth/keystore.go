package oauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/ai/internal/atomicjson"
	"github.com/latebit-io/nib/ai/internal/filelock"
)

// KeyStore persists API keys to disk, per profile name.
type KeyStore struct {
	path string
	mu   sync.RWMutex
	keys map[string]string
}

// NewKeyStore creates a KeyStore that reads and writes path.
func NewKeyStore(path string) (*KeyStore, error) {
	s := &KeyStore{
		path: path,
		keys: make(map[string]string),
	}
	if err := s.load(); err != nil {
		return nil, fmt.Errorf("keystore: load %s: %w", path, err)
	}
	return s, nil
}

// DefaultKeyStorePath returns keys.json in the product's directory.
func DefaultKeyStorePath() (string, error) {
	dir, err := brand.ConfigDir()
	if err != nil {
		return "", fmt.Errorf("keystore: resolve config dir: %w", err)
	}
	return filepath.Join(dir, "keys.json"), nil
}

// Get returns a profile's stored API key, or empty.
func (s *KeyStore) Get(profile string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.keys[profile]
}

// Put stores a profile's API key on disk.
func (s *KeyStore) Put(profile, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("keystore: empty key for profile %q", profile)
	}
	return s.mutate(func(keys map[string]string) bool {
		keys[profile] = key
		return true
	})
}

// Delete removes a profile's API key from disk.
func (s *KeyStore) Delete(profile string) error {
	return s.mutate(func(keys map[string]string) bool {
		if _, ok := keys[profile]; !ok {
			return false
		}
		delete(keys, profile)
		return true
	})
}

// mutate reloads under the file lock, applies fn, and saves.
func (s *KeyStore) mutate(fn func(keys map[string]string) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := filelock.Lock(s.path + ".lock")
	if err != nil {
		return fmt.Errorf("keystore: %w", err)
	}
	defer unlock()
	if err := s.load(); err != nil {
		return fmt.Errorf("keystore: reload %s: %w", s.path, err)
	}
	prev := maps.Clone(s.keys)
	if !fn(s.keys) {
		return nil
	}
	if err := s.save(); err != nil {
		s.keys = prev
		return err
	}
	return nil
}

// HasKey reports whether the profile has a non-empty key.
func (s *KeyStore) HasKey(profile string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.keys[profile]) != ""
}

// load replaces the cache from file; caller holds s.mu.
func (s *KeyStore) load() error {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		s.keys = make(map[string]string)
		return nil
	}
	if err != nil {
		return err
	}
	keys := make(map[string]string)
	if err := json.Unmarshal(data, &keys); err != nil {
		return err
	}
	// A file holding null is a store with no keys.
	if keys == nil {
		keys = make(map[string]string)
	}
	s.keys = keys
	return nil
}

// save writes the store atomically with owner-only permissions.
func (s *KeyStore) save() error {
	return atomicjson.Write(s.path, s.keys, 0o700, 0o600)
}
