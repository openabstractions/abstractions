//go:build !windows && !linux && (!darwin || !cgo)

package main

type ownedApplicationNativeImage struct{}

func (ownedApplicationNativeImage) admitNative(string) error { return nil }

func (h *heldApplicationManifest) ownedImage() ownedApplicationImage { return ownedApplicationImage{} }
