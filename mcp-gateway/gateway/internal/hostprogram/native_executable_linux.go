package hostprogram

import (
	"debug/elf"
	"errors"
	"io"
	"runtime"
)

// NativeExecutable admits a 64-bit ELF executable for this
// machine: a static program or a position-independent one with a program
// interpreter. A shared library, an object file or a script is refused.
func NativeExecutable(reader io.ReaderAt, size int64) error {
	var machine elf.Machine
	switch runtime.GOARCH {
	case "amd64":
		machine = elf.EM_X86_64
	case "arm64":
		machine = elf.EM_AARCH64
	default:
		return errors.New("native program: unsupported native architecture")
	}
	image, err := elf.NewFile(io.NewSectionReader(reader, 0, size))
	if err != nil {
		return errors.New("native program: executable ELF image required")
	}
	defer image.Close()
	if image.Class != elf.ELFCLASS64 || image.Machine != machine {
		return errors.New("native program: executable ELF image for this machine required")
	}
	switch image.Type {
	case elf.ET_EXEC:
		return nil
	case elf.ET_DYN:
		for _, program := range image.Progs {
			if program.Type == elf.PT_INTERP {
				return nil
			}
		}
	}
	return errors.New("native program: executable ELF image required")
}
