//go:build !unix

package ledger

// lockStream has no portable advisory lock on this platform. Appends still go through one
// write call per record, so a journal cannot be torn; only cross-process sequence numbering
// loses its guarantee, which the CLI reports as a degraded mode rather than an error.
func lockStream(path string, exclusive bool) (func() error, error) {
	return func() error { return nil }, nil
}

func isLockFailure(err error) bool { return false }
