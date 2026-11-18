//go:build darwin && cgo

package oasetup

import (
	"os"

	identity "github.com/openabstractions/abstraction-identity"
)

// OwnedApplicationNativeImage on macOS is the bundle's sealed resource
// evidence, or for a program outside a bundle the held signed file whose
// code directory hash the started process must run.
type OwnedApplicationNativeImage struct {
	Sealed *identity.SealedResourceEvidence
	File   *os.File
}

// admitNative adds nothing on macOS: the code signature of the sealed
// resource or the held file covers the image.
func (OwnedApplicationNativeImage) admitNative(string) error { return nil }

func (h *HeldApplicationManifest) OwnedImage() OwnedApplicationImage {
	if h == nil {
		return OwnedApplicationImage{}
	}
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return OwnedApplicationImage{Program: h.Program, Code: h.Code, Proof: h.Proof, Recheck: h.Recheck, Close: h.Close, OwnedApplicationNativeImage: OwnedApplicationNativeImage{Sealed: h.sealed, File: h.File}}
}
