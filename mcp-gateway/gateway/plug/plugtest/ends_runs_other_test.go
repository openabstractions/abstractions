//go:build !windows

package plugtest

import (
	"os"
	"syscall"
)

// runs reports whether the process pid has not exited.
func runs(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer p.Release()
	return p.Signal(syscall.Signal(0)) == nil
}
