//go:build !windows && !linux && (!darwin || !cgo)

package oasetup

import (
	"context"
	"os"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

type HeldApplicationManifest struct {
	Bytes       []byte
	Panel       []byte
	Code        identity.Code
	Proof       identity.Proof
	Signed      bool
	ImageSHA256 string
	ImageSize   int64
	Pinned      bool
	// file, program and image are the trust check's hold on systems
	// whose manifests are not read.
	File    *os.File
	Key     string
	Program string
	Image   fileid.Handle
}

func (*HeldApplicationManifest) Close() error { return nil }

func (*HeldApplicationManifest) Recheck(context.Context) error {
	return ErrApplicationManifestUnsupported
}

func OpenSignedApplicationManifest(context.Context, fileid.Peer, string) (*HeldApplicationManifest, error) {
	return nil, ErrApplicationManifestUnsupported
}

func ApplicationHeldPin(context.Context, *HeldApplicationManifest) (string, int64, error) {
	return "", 0, ErrApplicationManifestUnsupported
}

// OpenHeldApplicationImage holds a program image for PROGRAM review, which
// this platform does not run.
func OpenHeldApplicationImage(context.Context, fileid.Peer, string) (*HeldApplicationManifest, error) {
	return nil, ErrApplicationManifestUnsupported
}
