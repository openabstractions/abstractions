//go:build !windows

package plugtest

// fileHolders names no holder where Restart Manager is absent.
func fileHolders(string) string { return "holders are listed on Windows" }
