package oauth

import (
	"os"
	"path/filepath"
	"testing"
)

// TestKeyStore_NullFile checks a file holding null takes a key.
func TestKeyStore_NullFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Get("p"); got != "" {
		t.Errorf("Get on a null file = %q; want none", got)
	}
	if err := store.Put("p", "k"); err != nil {
		t.Fatal(err)
	}
	again, err := NewKeyStore(path)
	if err != nil || again.Get("p") != "k" {
		t.Errorf("after Put on a null file: %v, %q; want the key kept", err, again.Get("p"))
	}
}

// TestKeyStore_TwoStores checks one store's Put keeps another's key.
func TestKeyStore_TwoStores(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	first, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Put("a", "ka"); err != nil {
		t.Fatal(err)
	}
	if err := second.Put("b", "kb"); err != nil {
		t.Fatal(err)
	}
	if err := second.Delete("missing"); err != nil {
		t.Fatal(err)
	}
	both, err := NewKeyStore(path)
	if err != nil || both.Get("a") != "ka" || both.Get("b") != "kb" {
		t.Errorf("after Puts from two stores: %v, a=%q b=%q; want both", err, both.Get("a"), both.Get("b"))
	}
	if err := first.Delete("a"); err != nil {
		t.Fatal(err)
	}
	if again, err := NewKeyStore(path); err != nil || again.Get("a") != "" || again.Get("b") != "kb" {
		t.Errorf("after Delete: %v, a=%q b=%q; want only b", err, again.Get("a"), again.Get("b"))
	}
}

// TestKeyStore_FileRemoved checks a removed file empties a stale store.
func TestKeyStore_FileRemoved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	first, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Put("a", "ka"); err != nil {
		t.Fatal(err)
	}
	stale, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := stale.Put("b", "kb"); err != nil {
		t.Fatal(err)
	}
	if again, err := NewKeyStore(path); err != nil || again.Get("a") != "" || again.Get("b") != "kb" {
		t.Errorf("after a stale store's Put: %v, a=%q b=%q; want the removed key gone", err, again.Get("a"), again.Get("b"))
	}
}
