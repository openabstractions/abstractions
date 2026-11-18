//go:build !windows

package main

import "os"

// installElevated reports a command running as root; a test replaces it.
var installElevated = func() bool { return os.Geteuid() == 0 }
