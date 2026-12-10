//go:build unix

package ledger

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// lockStream takes an advisory lock on a sibling file of the journal, so several wp
// processes appending to one stream serialise instead of interleaving.
//
// The lock lives in its own file on purpose: locking the journal itself would make a reader
// that opens the file again in the same process block on its own lock.
func lockStream(path string, exclusive bool) (func() error, error) {
	lockPath := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".lock")
	// The stream directory may not exist yet: the first record of a feature creates it, and
	// the lock is taken before that write.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, err
	}
	return func() error {
		unlockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		closeErr := f.Close()
		if unlockErr != nil {
			return unlockErr
		}
		return closeErr
	}, nil
}

// isLockFailure reports the errors that mean "the lock is unavailable" rather than damage.
func isLockFailure(err error) bool {
	return errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) ||
		errors.Is(err, syscall.EACCES)
}
