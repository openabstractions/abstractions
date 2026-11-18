//go:build unix

package userpackage

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// holdStagingLock waits for and holds the lock on helper's staging entries,
// <staging>/<helper>.lock, so one install or removal of helper at a time
// clears and uses them. The system drops the lock when the process ends.
func holdStagingLock(staging, helper string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(staging, helper+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if stagingLockWait != nil {
		stagingLockWait()
	}
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX)
		if err != unix.EINTR {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}
