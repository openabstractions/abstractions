//go:build !windows

package oasetup

import "os"

func currentImageName() (string, error) { return os.Executable() }
