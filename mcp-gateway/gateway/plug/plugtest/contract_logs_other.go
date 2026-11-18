//go:build !windows

package plugtest

import "os"

// readShared reads name while another process writes it.
func readShared(name string) ([]byte, error) {
	return os.ReadFile(name)
}
