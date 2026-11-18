package main

// Windows image authority remains the existing held program/process handles.
type ownedApplicationNativeImage struct{}

func (ownedApplicationNativeImage) admitNative(string) error { return nil }
