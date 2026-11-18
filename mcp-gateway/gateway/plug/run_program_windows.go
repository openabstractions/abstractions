package plug

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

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

// endProgram ends p. Ending a program that already exited answers access
// denied; p's exit state then reads signalled and the answer is
// os.ErrProcessDone. Access denied on a program that still runs stays an
// error.
func endProgram(p *os.Process) error {
	err := p.Kill()
	if err == nil || !errors.Is(err, windows.ERROR_ACCESS_DENIED) || !programExited(p.Pid) {
		return err
	}
	return os.ErrProcessDone
}

// programExited reads, without waiting, whether the process pid has exited.
// The caller has not yet waited for its child, so pid still names it.
func programExited(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	event, err := windows.WaitForSingleObject(h, 0)
	return err == nil && event == windows.WAIT_OBJECT_0
}

// checkStartedFromHeld is startedFromHeld; tests replace it.
var checkStartedFromHeld = startedFromHeld

// startSuspended makes cmd's program start with its first thread suspended,
// so none of its code runs before its image is compared.
func startSuspended(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
}

// resumeStarted lets the suspended program p go on: it resumes each thread
// of p, which at that point is the first thread alone.
func resumeStarted(p *os.Process) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	resumed := 0
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != uint32(p.Pid) {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			return err
		}
		_, err = windows.ResumeThread(thread)
		windows.CloseHandle(thread)
		if err != nil {
			return err
		}
		resumed++
	}
	if resumed == 0 {
		return errors.New("the started program has no thread to resume")
	}
	return nil
}

// startedFromHeld reports nil when the process p runs the held file: the
// file Windows names the process image by is the held one.
func startedFromHeld(ctx context.Context, p *os.Process, held *os.File) error {
	want, err := fileid.FileKeyOf(held)
	if err != nil {
		return err
	}
	var image string
	if err := p.WithHandle(func(h uintptr) {
		buf := make([]uint16, windows.MAX_LONG_PATH)
		n := uint32(len(buf))
		if windows.QueryFullProcessImageName(windows.Handle(h), 0, &buf[0], &n) == nil {
			image = windows.UTF16ToString(buf[:n])
		}
	}); err != nil {
		return err
	}
	if image == "" {
		return errors.New("the started program's image cannot be read")
	}
	running, err := fileid.Open(ctx, fileid.Self, image, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return err
	}
	defer running.Close()
	if running.FileID().Key() != want {
		return errors.New("the started program runs another file than the held one")
	}
	return nil
}
