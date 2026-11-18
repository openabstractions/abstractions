//go:build linux

package main

import (
	"fmt"
	"io"
	"os"

	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"golang.org/x/sys/unix"
)

// ownedApplicationNativeImage on Linux is the held image's descriptor, which
// the start executes and RunsFile compares the started process with.
type ownedApplicationNativeImage struct {
	file *os.File
}

func (h *heldApplicationManifest) ownedImage() ownedApplicationImage {
	if h == nil {
		return ownedApplicationImage{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.file == nil {
		return ownedApplicationImage{}
	}
	return ownedApplicationImage{program: h.program, code: h.Code, proof: h.Proof, pinned: h.Pinned, recheck: h.Recheck, close: h.Close, ownedApplicationNativeImage: ownedApplicationNativeImage{file: h.file}}
}

// errOwnedImage names the check an image failed before its start.
type errOwnedImage struct {
	check, program string
	errno          error
}

func (e *errOwnedImage) Error() string {
	if e.errno != nil {
		return fmt.Sprintf("application host: %s: %s: %v", e.check, e.program, e.errno)
	}
	return fmt.Sprintf("application host: %s: %s", e.check, e.program)
}

func (e *errOwnedImage) Unwrap() error { return e.errno }

// admitNative refuses, through the held descriptor, an image another account
// could change or that would run with other rights: owned by neither this
// account nor root, writable by everyone or by a group other than this
// account's own (the group bits carry the ACL mask), set-user-ID or
// set-group-ID, a script, or under a folder another account may change
// (privatedir.CheckHeldChain).
func (n ownedApplicationNativeImage) admitNative(program string) error {
	if n.file == nil {
		return &errOwnedImage{check: "held file changed", program: program}
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(n.file.Fd()), &st); err != nil {
		return &errOwnedImage{check: "held file changed", program: program, errno: err}
	}
	if err := checkOwnedImageMode(program, st, os.Geteuid(), n.file); err != nil {
		return err
	}
	if err := privatedir.CheckHeldChain(n.file, program); err != nil {
		return &errOwnedImage{check: "writable by another account", program: program, errno: err}
	}
	return nil
}

func checkOwnedImageMode(program string, st unix.Stat_t, account int, file io.ReaderAt) error {
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return &errOwnedImage{check: "held file changed", program: program}
	}
	if int(st.Uid) != account && st.Uid != 0 {
		return &errOwnedImage{check: "writable by another account", program: program, errno: fmt.Errorf("owner uid %d", st.Uid)}
	}
	if st.Mode&0o002 != 0 || st.Mode&0o020 != 0 && !privatedir.PersonalGroup(int(st.Gid)) {
		return &errOwnedImage{check: "writable by another account", program: program, errno: fmt.Errorf("mode %#o", st.Mode&0o7777)}
	}
	if st.Mode&(unix.S_ISUID|unix.S_ISGID) != 0 {
		return &errOwnedImage{check: "set-ID image", program: program, errno: fmt.Errorf("mode %#o", st.Mode&0o7777)}
	}
	head := make([]byte, 2)
	if n, err := file.ReadAt(head, 0); n == 2 && string(head) == "#!" {
		return &errOwnedImage{check: "script image", program: program}
	} else if n < 2 && err != nil && err != io.EOF {
		return &errOwnedImage{check: "held file changed", program: program, errno: err}
	}
	return nil
}
