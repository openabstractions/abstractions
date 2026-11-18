//go:build !windows && !linux && (!darwin || !cgo)

package oasetup

type OwnedApplicationNativeImage struct{}

func (OwnedApplicationNativeImage) admitNative(string) error { return nil }

func (h *HeldApplicationManifest) OwnedImage() OwnedApplicationImage { return OwnedApplicationImage{} }
