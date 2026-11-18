package plug

import (
	"context"
	"errors"
	"os"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// holdProgramFile opens program for reading and shares it only for
// reading: while the handle is open nobody writes, replaces, renames or
// deletes it. A link is refused.
func holdProgramFile(program string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(program)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: program, Err: err}
	}
	file := os.NewFile(uintptr(h), program)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		return nil, errors.Join(errors.New("the program is a link or a folder"), file.Close())
	}
	return file, nil
}

// verifyHeldPublisher reads the held file's embedded signature and
// returns its publisher, or "" for a file without a trusted bound
// signature. An error is a signature that cannot be read now. Tests replace
// it.
var verifyHeldPublisher = func(file *os.File) (string, error) {
	code, proof, publisher, err := identity.VerifyHeldFilePublisher(file, nil)
	if err != nil {
		return "", err
	}
	if proof != identity.ProofBound || !code.Trusted || code.Catalog {
		return "", nil
	}
	return publisher, nil
}

// checksPublisher: the agent_host signer names a Windows publisher.
const checksPublisher = true

// heldPublisher is the held file's publisher.
func heldPublisher(file *os.File) (string, error) { return verifyHeldPublisher(file) }

// heldPath is the final path of the held file: the program starts from the
// file that is held, whatever link led to it.
func heldPath(ctx context.Context, file *os.File) (string, error) {
	h, err := fileid.FromFile(ctx, file)
	if err != nil {
		return "", err
	}
	defer h.Close()
	return h.FileID().Path(), nil
}
