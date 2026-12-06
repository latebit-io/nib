// Package filecap reads files under a hard size cap.
package filecap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// Read returns path's regular file, refusing one over max.
func Read(path string, max int64, kind string) ([]byte, error) {
	// The open does not wait for a FIFO's writer.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // caller constrains path; see callers.
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // close error dropped
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", path, ErrNotRegular)
	}
	if info.Size() > max {
		return nil, fmt.Errorf("%s is %d bytes, exceeds the %d-byte %s cap", path, info.Size(), max, kind)
	}
	// A file grown since stat is cut at max.
	return io.ReadAll(io.LimitReader(f, max))
}

// ErrTooLarge is in an oversized file's error chain.
var ErrTooLarge = errors.New("over the read cap")

// ErrNotRegular is in the error chain for non-regular files.
var ErrNotRegular = errors.New("not a regular file")

// ReadRoot reads name inside root, refusing one over max.
func ReadRoot(root *os.Root, name string, max int64) ([]byte, error) {
	// The open does not wait for a FIFO's writer.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // close error dropped
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", name, ErrNotRegular)
	}
	if info.Size() > max {
		return nil, fmt.Errorf("%s: %w (%d bytes allowed)", name, ErrTooLarge, max)
	}
	// Reads up to one byte past the cap.
	buf := bytes.NewBuffer(make([]byte, 0, info.Size()+bytes.MinRead))
	if _, err := buf.ReadFrom(io.LimitReader(f, max+1)); err != nil {
		return nil, err
	}
	data := buf.Bytes()
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s: %w (%d bytes allowed)", name, ErrTooLarge, max)
	}
	return data, nil
}

// ReadJSON decodes path's file into v; found reports presence.
func ReadJSON(path string, max int64, kind string, v any) (found bool, err error) {
	data, err := Read(path, max, kind)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return true, fmt.Errorf("%s: %w", path, err)
	}
	return true, nil
}
