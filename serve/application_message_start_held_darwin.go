//go:build darwin && cgo

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"syscall"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// openMessageStartHeld holds the program file by a descriptor of its own and
// admits it when the Security framework trusts the held file's signature.
func openMessageStartHeld(ctx context.Context, program string) (_ *oasetup.HeldApplicationManifest, err error) {
	image, err := fileid.Open(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return nil, err
	}
	if image.FileID().IsDir() {
		return nil, errors.Join(errors.New("message start: the program is a folder"), image.Close())
	}
	path, key := image.FileID().Path(), image.FileID().Key()
	fd, err := syscall.Dup(int(image.File().Fd()))
	if err = errors.Join(err, image.Close()); err != nil {
		if fd > 0 {
			_ = syscall.Close(fd)
		}
		return nil, err
	}
	syscall.CloseOnExec(fd)
	h := &oasetup.HeldApplicationManifest{File: os.NewFile(uintptr(fd), path), Program: path, Key: key, Stamp: new(syscall.Stat_t)}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.Close())
		}
	}()
	if err = syscall.Fstat(fd, h.Stamp); err != nil {
		return nil, err
	}
	if h.Stamp.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return nil, errors.New("message start: the program is not a regular file")
	}
	h.Code, h.Proof, err = identity.VerifyHeldFile(h.File, nil)
	if err != nil {
		return nil, err
	}
	if !h.Code.Trusted || h.Proof != identity.ProofBound {
		return nil, errors.New("message start: the program's signature is not trusted")
	}
	h.Signed = true
	if err = h.Recheck(ctx); err != nil {
		return nil, err
	}
	return h, nil
}
