package main

import "golang.org/x/sys/unix"

// handleInheritable reports whether descriptor h lacks FD_CLOEXEC.
func handleInheritable(h uintptr) (bool, error) {
	flags, err := unix.FcntlInt(h, unix.F_GETFD, 0)
	return flags&unix.FD_CLOEXEC == 0, err
}
