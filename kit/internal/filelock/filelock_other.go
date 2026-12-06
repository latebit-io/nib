//go:build !unix

package filelock

// Lock is a no-op where flock is unavailable.
func Lock(string) (unlock func(), err error) {
	return func() {}, nil
}
