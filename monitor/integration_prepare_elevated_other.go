//go:build !windows

package main

import "os"

// preparationElevated reports a process running as root: the preparation
// step runs as the installing person only.
func preparationElevated() bool { return os.Geteuid() == 0 }
