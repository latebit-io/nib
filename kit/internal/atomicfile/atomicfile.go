// Package atomicfile replaces a file's content in one step.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// Write puts data at path, creating its directory with dirPerm.
func Write(path string, data []byte, dirPerm, filePerm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // remove error dropped
	if err := write(tmp, data, filePerm); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// write fills tmp, sets perm, syncs and closes it.
func write(tmp *os.File, data []byte, perm os.FileMode) error {
	_, err := tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(perm)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	return err
}
