//go:build !windows

package main

import "os"

// openSharedRead opens path for reading.
func openSharedRead(path string) (*os.File, error) { return os.Open(path) }
