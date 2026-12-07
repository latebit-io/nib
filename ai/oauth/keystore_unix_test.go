//go:build unix

package oauth

import (
	"fmt"
	"path/filepath"
	"testing"
)

// TestKeyStore_ConcurrentStores checks saves from many stores all land.
func TestKeyStore_ConcurrentStores(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	const n = 32
	errs := make(chan error, n)
	for i := range n {
		go func() {
			store, err := NewKeyStore(path)
			if err == nil {
				err = store.Put(fmt.Sprintf("p%d", i), fmt.Sprintf("k%d", i))
			}
			errs <- err
		}()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	store, err := NewKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if got := store.Get(fmt.Sprintf("p%d", i)); got != fmt.Sprintf("k%d", i) {
			t.Errorf("p%d = %q; want k%d", i, got, i)
		}
	}
}
