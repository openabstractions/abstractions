//go:build !windows && !unix

package downloadspace

import "errors"

// Read returns the free and total bytes of the volume holding folder.
func Read(string) (uint64, uint64, error) {
	return 0, 0, errors.ErrUnsupported
}
