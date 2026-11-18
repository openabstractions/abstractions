package oasetup

import (
	"context"
	"errors"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
)

// The signed DATA reader supplies these values from its still-live hold.
// Its native held type remains owned by application_manifest_windows.go.
type OwnedApplicationImage struct {
	OwnedApplicationNativeImage
	Program string
	Code    identity.Code
	Proof   identity.Proof
	// pinned is an unsigned image whose held SHA-256 and size matched the
	// registration the person kept, under this same hold.
	Pinned  bool
	Recheck func(context.Context) error
	Close   func() error
	// started, when set, runs once the program has started from the held
	// file; the hold then stops keeping the file from being moved aside.
	Started func()
	// env is the started instance's environment.
	Env []string
}

func (image OwnedApplicationImage) Admit(ctx context.Context) error {
	if image.Recheck == nil || image.Close == nil || !(image.Code.Trusted && image.Proof == identity.ProofBound || image.Pinned) || image.Code.SharedInterpreter || !filepath.IsAbs(image.Program) || filepath.Clean(image.Program) != image.Program {
		return errors.New("application host: no held trusted own image")
	}
	if err := image.Recheck(ctx); err != nil {
		return err
	}
	if err := image.admitNative(image.Program); err != nil {
		return err
	}
	// VerifyFile's Code does not populate script-host facts. Use their existing
	// owner against this still-held image rather than trusting zero flags.
	if identity.ScriptHostProgram(image.Program, image.Code) {
		return errors.New("application host: shared interpreter is not an own host")
	}
	return ctx.Err()
}
