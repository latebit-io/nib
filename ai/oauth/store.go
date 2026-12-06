package oauth

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/ai/internal/atomicjson"
	"github.com/latebit-io/nib/ai/internal/filelock"
)

// Store persists OAuth tokens to disk.
type Store struct {
	path string
	mu   sync.RWMutex
	data map[ProviderID]*Token
}

// NewStore creates a Store that reads and writes path.
func NewStore(path string) (*Store, error) {
	s := &Store{
		path: path,
		data: make(map[ProviderID]*Token),
	}
	if err := s.load(); err != nil {
		return nil, fmt.Errorf("oauth store: load %s: %w", path, err)
	}
	return s, nil
}

// DefaultStorePath returns auth.json in the product's directory.
func DefaultStorePath() (string, error) {
	dir, err := brand.ConfigDir()
	if err != nil {
		return "", fmt.Errorf("oauth: resolve config dir: %w", err)
	}
	return filepath.Join(dir, "auth.json"), nil
}

// Get returns a provider's stored token, or nil.
func (s *Store) Get(id ProviderID) *Token {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t := s.data[id]
	if t == nil {
		return nil
	}
	// Return a copy.
	cp := *t
	return &cp
}

// Put stores a copy of tok and persists it.
func (s *Store) Put(id ProviderID, tok *Token) error {
	if tok == nil {
		return fmt.Errorf("oauth store: nil token for %s", id)
	}
	cp := *tok
	return s.mutate(func(data map[ProviderID]*Token) bool {
		data[id] = &cp
		return true
	})
}

// Delete removes a provider's token and persists to disk.
func (s *Store) Delete(id ProviderID) error {
	return s.DeleteIf(id, func(Token) bool { return true })
}

// DeleteIf removes the provider's token when match accepts it.
func (s *Store) DeleteIf(id ProviderID, match func(Token) bool) error {
	return s.mutate(func(data map[ProviderID]*Token) bool {
		prev, ok := data[id]
		if !ok || !match(*prev) {
			return false
		}
		delete(data, id)
		return true
	})
}

// Reload re-reads the token file.
func (s *Store) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

// mutate reloads, applies fn and saves under both locks.
func (s *Store) mutate(fn func(data map[ProviderID]*Token) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := filelock.Lock(s.path + ".lock")
	if err != nil {
		return fmt.Errorf("oauth store: %w", err)
	}
	defer unlock()
	if err := s.load(); err != nil {
		return fmt.Errorf("oauth store: reload %s: %w", s.path, err)
	}
	prev := maps.Clone(s.data)
	if !fn(s.data) {
		return nil
	}
	if err := s.save(); err != nil {
		s.data = prev
		return err
	}
	return nil
}

// HasToken reports whether the provider has a valid token.
func (s *Store) HasToken(id ProviderID) bool {
	t := s.Get(id)
	return t.Valid()
}

// load replaces the cache from file; caller holds s.mu.
func (s *Store) load() error {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		s.data = make(map[ProviderID]*Token)
		return nil
	}
	if err != nil {
		return err
	}
	data := make(map[ProviderID]*Token)
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	// Nil entries are dropped.
	maps.DeleteFunc(data, func(_ ProviderID, t *Token) bool { return t == nil })
	s.data = data
	return nil
}

// save writes the store atomically with owner-only permissions.
func (s *Store) save() error {
	return atomicjson.Write(s.path, s.data, 0o700, 0o600)
}
