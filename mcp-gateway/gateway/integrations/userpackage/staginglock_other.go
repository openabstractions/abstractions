//go:build !unix

package userpackage

// holdStagingLock holds nothing: per-user packages install on Linux and macOS.
func holdStagingLock(string, string) (func(), error) { return func() {}, nil }
