package oasetup

import (
	"context"
	"errors"

	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

func CurrentImageName() (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(windows.CurrentProcess(), 0, &buf[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// RunningImageHold retains the native image and its process-reported
// spelling through the caller's checks.
type RunningImageHold struct {
	*HeldApplicationManifest
	name    string
	current func() (string, error)
}

func OpenRunningImage(ctx context.Context, current func() (string, error)) (*RunningImageHold, error) {
	name, err := current()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(name) {
		return nil, errors.New("runtime image: current name unavailable")
	}
	held, err := OpenHeldApplicationImage(ctx, fileid.Self, name)
	if err != nil {
		return nil, err
	}
	return &RunningImageHold{HeldApplicationManifest: held, name: name, current: current}, nil
}

func (h *RunningImageHold) Recheck(ctx context.Context) error {
	after, err := h.current()
	if err != nil {
		return err
	}
	if after != h.name {
		return errors.New("runtime image: current name changed during verification")
	}
	if err := h.HeldApplicationManifest.Recheck(ctx); err != nil {
		return err
	}
	if after != h.Program {
		// Recheck any distinct process spelling against the same held file.
		occurrence, err := fileid.Open(ctx, fileid.Self, after, fileid.Options{Links: fileid.RefuseLinks})
		if err != nil {
			return err
		}
		defer occurrence.Close()
		if occurrence.FileID().Key() != h.Key {
			return errors.New("runtime image: current name no longer names the held file")
		}
	}
	return nil
}

// HoldRunningImageSigner binds the current runtime's publisher to its held
// image. An explicitly allowed unsigned preview returns an empty key and the
// same checked image hold. The caller owns the hold on success.
func HoldRunningImageSigner(ctx context.Context, current func() (string, error), allowUnsigned bool) (_ *RunningImageHold, _ string, err error) {
	held, err := OpenRunningImage(ctx, current)
	if err != nil {
		return nil, "", err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, held.Close())
		}
	}()
	code, proof, key, err := identity.VerifyHeldFilePublisher(held.File, nil)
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
