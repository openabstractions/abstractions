//go:build darwin

package main

import (
	"errors"

	"golang.org/x/sys/unix"
)

// awaitChildExit returns once the child pid has exited and before it is
// reaped: until the runtime's Wait reaps it, the pid names this exited child
// and no other process. The kernel's exit event wakes it (kqueue NOTE_EXIT);
// a child already exited is refused registration with ESRCH. Any other
// failure returns at once, and the caller's Wait still waits for the exit.
func awaitChildExit(pid int) {
	kq, err := unix.Kqueue()
	if err != nil {
		return
	}
	defer unix.Close(kq)
	change := []unix.Kevent_t{{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_ONESHOT, Fflags: unix.NOTE_EXIT}}
	events := make([]unix.Kevent_t, 1)
	for {
		// The exit event, or the registration's own error (ESRCH for a child
		// already exited), comes back as one event.
		n, err := unix.Kevent(kq, change, events, nil)
		if !errors.Is(err, unix.EINTR) && (err != nil || n > 0) {
			return
		}
		// An interrupted wait keeps its applied registration.
		change = nil
	}
}
