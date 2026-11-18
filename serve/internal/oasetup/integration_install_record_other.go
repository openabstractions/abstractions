//go:build !windows

package oasetup

import "os"

// OpenSharedRead opens path for reading.
func OpenSharedRead(path string) (*os.File, error) { return os.Open(path) }
