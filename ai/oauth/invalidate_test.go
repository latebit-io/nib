package oauth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// seedOpenAIStore returns a temp-file store holding tok for OpenAI.
func seedOpenAIStore(t *testing.T, tok *Token) *Store {
	t.Helper()
	store, err := NewStore(filepath.Join(t.TempDir(), "auth.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.Put(ProviderOpenAI, tok); err != nil {
		t.Fatalf("Put: %v", err)
	}
	return store
}

// newStoreWithOpenAIToken returns a store holding a valid OpenAI token.
func newStoreWithOpenAIToken(t *testing.T) *Store {
	t.Helper()
	store := seedOpenAIStore(t, &Token{
		AccessToken:  "access",
		RefreshToken: "refresh",
		ExpiresAt:    time.Now().Add(time.Hour),
	})
	if !store.HasToken(ProviderOpenAI) {
		t.Fatal("precondition: seeded token should be valid")
	}
	return store
}

func TestOpenAITokenSource_InvalidateDeletesToken(t *testing.T) {
	store := newStoreWithOpenAIToken(t)
	src := NewOpenAITokenSource(store)

	if err := src.Invalidate(); err != nil {
		t.Fatalf("Invalidate: %v", err)
	}
	if store.HasToken(ProviderOpenAI) {
		t.Error("token still present after Invalidate; HasToken must report false so connect is re-offered")
	}
	if store.Get(ProviderOpenAI) != nil {
		t.Error("Get returned a token after Invalidate; want nil")
	}
}

func TestAuthenticator_InvalidateDelegatesToSource(t *testing.T) {
	store := newStoreWithOpenAIToken(t)
	auth := NewAuthenticator(NewOpenAITokenSource(store))

	auth.Invalidate()

	if store.HasToken(ProviderOpenAI) {
		t.Error("Authenticator.Invalidate did not clear the token through the source")
	}
}

// nonInvalidatableSource is a TokenSource without an Invalidate method.
type nonInvalidatableSource struct{}

func (nonInvalidatableSource) Token(context.Context) (*Token, error) {
	return &Token{AccessToken: "x"}, nil
}

func TestAuthenticator_InvalidateIsNoOpForNonInvalidatableSource(t *testing.T) {
	auth := NewAuthenticator(nonInvalidatableSource{})
	// Must not panic; a source that cannot invalidate stays usable.
	auth.Invalidate()
}

// erroringSource is invalidatable but always fails to delete.
type erroringSource struct{}

func (erroringSource) Token(context.Context) (*Token, error) { return &Token{AccessToken: "x"}, nil }
func (erroringSource) Invalidate() error                     { return errors.New("delete failed") }

func TestAuthenticator_InvalidateLogsSourceError(t *testing.T) {
	// Authenticator must log the source's Invalidate error.
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(prev)

	auth := NewAuthenticator(erroringSource{})
	auth.Invalidate()

	if !strings.Contains(buf.String(), "token invalidation failed") {
		t.Errorf("expected warn log when source Invalidate fails; got %q", buf.String())
	}
}
