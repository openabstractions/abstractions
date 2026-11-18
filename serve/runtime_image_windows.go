package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// ownRuntimeImageWatch watches this process's image. os.Executable keeps the
// path the loader started it from; QueryFullProcessImageName names the image
// file where it is now, which is the name a client reads for this server.
func ownRuntimeImageWatch() (runtimeImageWatch, bool) {
	launched, err := os.Executable()
	if err != nil || launched == "" {
		return runtimeImageWatch{}, false
	}
	return runtimeImageWatch{launched: launched, current: currentImageName}, true
}

func currentImageName() (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(windows.CurrentProcess(), 0, &buf[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// runningImageHold retains the native image and its process-reported
// spelling through the caller's checks.
type runningImageHold struct {
	*heldApplicationManifest
	name    string
	current func() (string, error)
}

func openRunningImage(ctx context.Context, current func() (string, error)) (*runningImageHold, error) {
	name, err := current()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(name) {
		return nil, errors.New("runtime image: current name unavailable")
	}
	held, err := openHeldApplicationImage(ctx, fileid.Self, name)
	if err != nil {
		return nil, err
	}
	return &runningImageHold{heldApplicationManifest: held, name: name, current: current}, nil
}

func (h *runningImageHold) Recheck(ctx context.Context) error {
	after, err := h.current()
	if err != nil {
		return err
	}
	if after != h.name {
		return errors.New("runtime image: current name changed during verification")
	}
	if err := h.heldApplicationManifest.Recheck(ctx); err != nil {
		return err
	}
	if after != h.program {
		// Recheck any distinct process spelling against the same held file.
		occurrence, err := fileid.Open(ctx, fileid.Self, after, fileid.Options{Links: fileid.RefuseLinks})
		if err != nil {
			return err
		}
		defer occurrence.Close()
		if occurrence.FileID().Key() != h.key {
			return errors.New("runtime image: current name no longer names the held file")
		}
	}
	return nil
}

// holdRunningImageSigner binds the current runtime's publisher to its held
// image. An explicitly allowed unsigned preview returns an empty key and the
// same checked image hold. The caller owns the hold on success.
func holdRunningImageSigner(ctx context.Context, current func() (string, error), allowUnsigned bool) (_ *runningImageHold, _ string, err error) {
	held, err := openRunningImage(ctx, current)
	if err != nil {
		return nil, "", err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, held.Close())
		}
	}()
	code, proof, key, err := identity.VerifyHeldFilePublisher(held.file, nil)
	if err != nil {
		return nil, "", err
	}
	signed := proof == identity.ProofBound && code.Trusted && !code.Catalog && key != ""
	unsigned := allowUnsigned && proof == identity.ProofUnsigned && !code.Trusted && !code.Catalog && key == ""
	if !signed && !unsigned {
		return nil, "", errors.New("runtime image: embedded publisher unavailable")
	}
	if err := held.Recheck(ctx); err != nil {
		return nil, "", err
	}
	held.Code, held.Proof, held.Signed = code, proof, signed
	return held, key, nil
}

func readRuntimeSigner() (string, bool) {
	held, _, err := holdRunningImageSigner(context.Background(), currentImageName, false)
	if err != nil {
		return "", false
	}
	if err := held.Close(); err != nil || held.Code.Subject == "" {
		return "", false
	}
	return held.Code.Subject, true
}
