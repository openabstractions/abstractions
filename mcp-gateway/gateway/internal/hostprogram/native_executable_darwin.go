package hostprogram

import (
	"debug/macho"
	"errors"
	"io"
	"runtime"
)

// NativeExecutable admits a Mach-O executable, or a universal file with an
// executable slice, for this machine. A library, bundle or script is refused.
func NativeExecutable(reader io.ReaderAt, size int64) error {
	var cpu macho.Cpu
	switch runtime.GOARCH {
	case "arm64":
		cpu = macho.CpuArm64
	case "amd64":
		cpu = macho.CpuAmd64
	default:
		return errors.New("native program: unsupported native architecture")
	}
	if image, err := macho.NewFile(io.NewSectionReader(reader, 0, size)); err == nil {
		defer image.Close()
		if image.Type == macho.TypeExec && image.Cpu == cpu {
			return nil
		}
	} else if image, err := macho.NewFatFile(io.NewSectionReader(reader, 0, size)); err == nil {
		defer image.Close()
		for _, arch := range image.Arches {
			if arch.Cpu == cpu && arch.File.Type == macho.TypeExec {
				return nil
			}
		}
	}
	return errors.New("native program: executable Mach-O native slice required")
}
