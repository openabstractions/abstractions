//go:build !windows && !linux && (!darwin || !cgo)

package main

import (
	"context"
	"os"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

type heldApplicationManifest struct {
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
	file    *os.File
	key     string
	program string
	image   fileid.Handle
}

func (*heldApplicationManifest) Close() error { return nil }
func (*heldApplicationManifest) Recheck(context.Context) error {
	return errApplicationManifestUnsupported
}
func openSignedApplicationManifest(context.Context, fileid.Peer, string) (*heldApplicationManifest, error) {
	return nil, errApplicationManifestUnsupported
}
func applicationHeldPin(context.Context, *heldApplicationManifest) (string, int64, error) {
	return "", 0, errApplicationManifestUnsupported
}

// openHeldApplicationImage holds a program image for PROGRAM review, which
// this platform does not run.
func openHeldApplicationImage(context.Context, fileid.Peer, string) (*heldApplicationManifest, error) {
	return nil, errApplicationManifestUnsupported
}
