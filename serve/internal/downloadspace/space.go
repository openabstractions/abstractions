// Package downloadspace owns Serve's local download volume policy (DL-R45).
package downloadspace

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	download "github.com/openabstractions/abstraction-download/go"
)

const (
	floorCap   = 1 << 30
	comfortCap = 20 << 30
	small      = 64 << 20
)

// Floor is the free space a managed download leaves on its local volume.
func Floor(total uint64) uint64 {
	return min(total/50, floorCap)
}

// Policy checks local writes. Its zero value uses the native volume read and
// reports refusals in bytes. Serve supplies its display formatter and warning.
type Policy struct {
	Read   func(folder string) (free, total uint64, err error)
	Format func(int64) string
	Warn   func(string)
}

// Check refuses a write that would cross the local floor. An unreadable
// volume takes the download. Large writes below the comfort line warn and
// continue when a warning callback is supplied.
func (p Policy) Check(folder string, additional int64) error {
	read := p.Read
	if read == nil {
		read = Read
	}
	free, total, err := read(folder)
	if err != nil || additional <= 0 {
		return nil
	}
	format := p.Format
	if format == nil {
		format = func(bytes int64) string { return strconv.FormatInt(bytes, 10) + " B" }
	}
	floor := Floor(total)
	if free < floor || uint64(additional) > free-floor {
		disk := "the disk"
		if volume := filepath.VolumeName(folder); volume != "" && !strings.HasPrefix(volume, `\\`) {
			disk += " " + volume
		}
		return download.Terminal(fmt.Errorf("%w: this download needs %s and %s has %s free; OpenAbstractions keeps %s free",
			download.ErrDiskFloor, format(additional), disk, format(int64(free)), format(int64(floor))))
	}
	remaining := free - uint64(additional)
	if p.Warn != nil && additional >= small && remaining < min(total/10, comfortCap) {
		p.Warn(fmt.Sprintf("download: your disk is nearly full: a %s download leaves %s free", format(additional), format(int64(remaining))))
	}
	return nil
}
