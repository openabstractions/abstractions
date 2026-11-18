//go:build linux

package oasetup

import (
	"fmt"
	"io"
	"os"

	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"golang.org/x/sys/unix"
)

// OwnedApplicationNativeImage on Linux is the held image's descriptor, which
// the start executes and RunsFile compares the started process with.
type OwnedApplicationNativeImage struct {
	File *os.File
}

func (h *HeldApplicationManifest) OwnedImage() OwnedApplicationImage {
	if h == nil {
		return OwnedApplicationImage{}
	}
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if h.File == nil {
		return OwnedApplicationImage{}
	}
	return OwnedApplicationImage{Program: h.Program, Code: h.Code, Proof: h.Proof, Pinned: h.Pinned, Recheck: h.Recheck, Close: h.Close, OwnedApplicationNativeImage: OwnedApplicationNativeImage{File: h.File}}
}

// ErrOwnedImage names the check an image failed before its start.
type ErrOwnedImage struct {
	Check, program string
	errno          error
}

func (e *ErrOwnedImage) Error() string {
	if e.errno != nil {
		return fmt.Sprintf("application host: %s: %s: %v", e.Check, e.program, e.errno)
	}
	return fmt.Sprintf("application host: %s: %s", e.Check, e.program)
}

func (e *ErrOwnedImage) Unwrap() error { return e.errno }

// admitNative refuses, through the held descriptor, an image another account
// could change or that would run with other rights: owned by neither this
// account nor root, writable by everyone or by a group other than this
// account's own (the group bits carry the ACL mask), set-user-ID or
// set-group-ID, a script, or under a folder another account may change
// (privatedir.CheckHeldChain).
func (n OwnedApplicationNativeImage) admitNative(program string) error {
	if n.File == nil {
		return &ErrOwnedImage{Check: "held file changed", program: program}
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(n.File.Fd()), &st); err != nil {
		return &ErrOwnedImage{Check: "held file changed", program: program, errno: err}
	}
	if err := checkOwnedImageMode(program, st, os.Geteuid(), n.File); err != nil {
		return err
	}
	if err := privatedir.CheckHeldChain(n.File, program); err != nil {
		return &ErrOwnedImage{Check: "writable by another account", program: program, errno: err}
	}
	return nil
}

func checkOwnedImageMode(program string, st unix.Stat_t, account int, file io.ReaderAt) error {
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return &ErrOwnedImage{Check: "held file changed", program: program}
	}
	if int(st.Uid) != account && st.Uid != 0 {
		return &ErrOwnedImage{Check: "writable by another account", program: program, errno: fmt.Errorf("owner uid %d", st.Uid)}
	}
	if st.Mode&0o002 != 0 || st.Mode&0o020 != 0 && !privatedir.PersonalGroup(int(st.Gid)) {
		return &ErrOwnedImage{Check: "writable by another account", program: program, errno: fmt.Errorf("mode %#o", st.Mode&0o7777)}
	}
	if st.Mode&(unix.S_ISUID|unix.S_ISGID) != 0 {
		return &ErrOwnedImage{Check: "set-ID image", program: program, errno: fmt.Errorf("mode %#o", st.Mode&0o7777)}
	}
	head := make([]byte, 2)
	if n, err := file.ReadAt(head, 0); n == 2 && string(head) == "#!" {
		return &ErrOwnedImage{Check: "script image", program: program}
	} else if n < 2 && err != nil && err != io.EOF {
		return &ErrOwnedImage{Check: "held file changed", program: program, errno: err}
	}
	return nil
}
