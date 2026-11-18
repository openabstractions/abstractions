//go:build !windows

package main

import "testing"

// reportNativeTestEvent writes no native row where the test cannot write
// one without privileges; the view test then checks OA rows alone.
func reportNativeTestEvent(t *testing.T, source, message string) bool { return false }
