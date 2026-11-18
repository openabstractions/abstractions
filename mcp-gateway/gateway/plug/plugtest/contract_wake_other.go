//go:build !windows && !linux

package plugtest

// helperStartMissing names why the runtime cannot start the plug's helper
// on this machine, which a closed chat's wake needs, or "".
func helperStartMissing() string { return "" }
