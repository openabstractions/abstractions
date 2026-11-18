package oasetup

// Windows image authority remains the existing held program/process handles.
type OwnedApplicationNativeImage struct{}

func (OwnedApplicationNativeImage) admitNative(string) error { return nil }
