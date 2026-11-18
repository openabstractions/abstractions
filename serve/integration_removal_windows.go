//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"runtime"

	"golang.org/x/sys/windows"
)

// installerExecuteMutex names the mutex Windows Installer holds while it
// processes an installation transaction. Tests replace it with a test-owned
// name.
var installerExecuteMutex = `Global\_MSIExecute`

// errInstallerAbandoned is a mutex whose owner ended without releasing it. It
// says nothing about the files that transaction left.
var errInstallerAbandoned = errors.New("the installer transaction ended without finishing")

// integrationRemovalCheck reads whether a Windows Installer transaction is
// running. A missing or free mutex means none runs. A held mutex keeps the
// registration and returns the channel that tells the transaction's end. Any
// other answer leaves the decision unknown.
func integrationRemovalCheck(ctx context.Context) integrationRemovalDecision {
	name, err := windows.UTF16PtrFromString(installerExecuteMutex)
	if err != nil {
		return integrationRemovalDecision{cause: fmt.Errorf("installer mutex name: %w", err)}
	}
	mutex, err := windows.OpenMutex(windows.SYNCHRONIZE|windows.MUTEX_MODIFY_STATE, false, name)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return integrationRemovalDecision{remove: true}
	}
	if err != nil {
		return integrationRemovalDecision{cause: fmt.Errorf("installer mutex unreadable: %w", err)}
	}
	held, err := installerMutexHeld(mutex)
	if err != nil || !held {
		_ = windows.CloseHandle(mutex)
		return integrationRemovalDecision{remove: err == nil, cause: err}
	}
	wait, err := awaitInstallerTransactionEnd(ctx, mutex)
	return integrationRemovalDecision{wait: wait, cause: err}
}

// installerMutexHeld reports whether another thread owns mutex now. A free
// mutex is taken and released on one thread.
func installerMutexHeld(mutex windows.Handle) (bool, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	state, err := windows.WaitForSingleObject(mutex, 0)
	if err == nil && state == uint32(windows.WAIT_TIMEOUT) {
		return true, nil
	}
	return false, releaseInstallerMutex(mutex, state, err)
}

// releaseInstallerMutex gives back a mutex that a wait answered with state,
// and returns nil only when the wait took a cleanly released mutex.
func releaseInstallerMutex(mutex windows.Handle, state uint32, waitErr error) error {
	if waitErr != nil {
		return fmt.Errorf("installer mutex wait: %w", waitErr)
	}
	if state != windows.WAIT_OBJECT_0 && state != windows.WAIT_ABANDONED {
		return fmt.Errorf("installer mutex wait state %d", state)
	}
	if err := windows.ReleaseMutex(mutex); err != nil {
		return fmt.Errorf("installer mutex release: %w", err)
	}
	if state == windows.WAIT_ABANDONED {
		return errInstallerAbandoned
	}
	return nil
}

// awaitInstallerTransactionEnd owns mutex and tells its release, or closes the
// channel when ctx ends. It sets no deadline and holds no lock.
func awaitInstallerTransactionEnd(ctx context.Context, mutex windows.Handle) (<-chan error, error) {
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(mutex)
		return nil, fmt.Errorf("installer mutex stop event: %w", err)
	}
	ended := make(chan error, 1)
	go func() {
		defer close(ended)
		defer windows.CloseHandle(mutex)
		defer windows.CloseHandle(stop)
		signalled := make(chan struct{})
		cancel := context.AfterFunc(ctx, func() {
			defer close(signalled)
			_ = windows.SetEvent(stop)
		})
		// The event outlives a cancel that already runs.
		defer func() {
			if !cancel() {
				<-signalled
			}
		}()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		state, err := windows.WaitForMultipleObjects([]windows.Handle{mutex, stop}, false, windows.INFINITE)
		if err == nil && state == windows.WAIT_OBJECT_0+1 {
			return
		}
		ended <- releaseInstallerMutex(mutex, state, err)
	}()
	return ended, nil
}
