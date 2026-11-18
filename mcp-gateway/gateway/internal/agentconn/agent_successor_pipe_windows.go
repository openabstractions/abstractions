package agentconn

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var ntOpenSuccessorPipe = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtOpenFile")

// Open an unnamed NPFS pair. Open the write end relative to the held read
// end, as with the private section pipe. Only the helper's end uses overlapped
// I/O. The successor still receives ordinary synchronous standard handles.
func agentSuccessorPipe(parentReads bool) (parent, child *os.File, err error) {
	rootName, err := windows.NewNTUnicodeString(`\Device\NamedPipe\`)
	if err != nil {
		return nil, nil, err
	}
	attrs := windows.OBJECT_ATTRIBUTES{ObjectName: rootName}
	attrs.Length = uint32(unsafe.Sizeof(attrs))
	var status windows.IO_STATUS_BLOCK
	var root windows.Handle
	if err := windows.NtCreateFile(&root, windows.SYNCHRONIZE|windows.GENERIC_READ, &attrs, &status, nil, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.FILE_OPEN, windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0); err != nil {
		return nil, nil, err
	}
	defer windows.CloseHandle(root)
	attrs.RootDirectory, attrs.ObjectName = root, &windows.NTUnicodeString{}
	const capacity = 4096
	const npfsDefaultWait = -50 * 10_000 // 50 ms, the required NPFS default in 100 ns units.
	wait := int64(npfsDefaultWait)
	var read, write windows.Handle
	var readMode uint32
	writeMode := uint32(windows.FILE_NON_DIRECTORY_FILE)
	if parentReads {
		writeMode |= windows.FILE_SYNCHRONOUS_IO_NONALERT
	} else {
		readMode = windows.FILE_SYNCHRONOUS_IO_NONALERT
	}
	if err := windows.NtCreateNamedPipeFile(&read, windows.SYNCHRONIZE|windows.GENERIC_READ, &attrs, &status,
		windows.FILE_SHARE_WRITE, windows.FILE_CREATE, readMode, windows.FILE_PIPE_BYTE_STREAM_TYPE,
		windows.FILE_PIPE_BYTE_STREAM_MODE, windows.FILE_PIPE_QUEUE_OPERATION, 1, capacity, capacity, &wait); err != nil {
		return nil, nil, err
	}
	attrs.RootDirectory = read
	if err := ntOpenSuccessorPipe.Find(); err != nil {
		windows.CloseHandle(read)
		return nil, nil, err
	}
	const writeAccess = windows.SYNCHRONIZE | windows.GENERIC_WRITE | windows.FILE_READ_ATTRIBUTES
	result, _, _ := syscall.SyscallN(ntOpenSuccessorPipe.Addr(), uintptr(unsafe.Pointer(&write)), writeAccess,
		uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&status)), 0, uintptr(writeMode))
	if status := windows.NTStatus(result); status != windows.STATUS_SUCCESS {
		windows.CloseHandle(read)
		return nil, nil, status
	}
	parentHandle, childHandle := read, write
	if !parentReads {
		parentHandle, childHandle = write, read
	}
	// Go skips overlapped detection for the numeric value cached as Stdin.
	// As in Identity's pipe adopter, retire that number before adoption.
	if syscall.Handle(parentHandle) == syscall.Stdin {
		var duplicate windows.Handle
		self := windows.CurrentProcess()
		if err := windows.DuplicateHandle(self, parentHandle, self, &duplicate, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return nil, nil, errors.Join(err, windows.CloseHandle(parentHandle), windows.CloseHandle(childHandle))
		}
		if err := windows.CloseHandle(parentHandle); err != nil {
			return nil, nil, errors.Join(err, windows.CloseHandle(duplicate), windows.CloseHandle(childHandle))
		}
		parentHandle = duplicate
	}
	parent = os.NewFile(uintptr(parentHandle), "helper-parent-pipe")
	child = os.NewFile(uintptr(childHandle), "helper-child-pipe")
	if err := parent.SetDeadline(time.Time{}); err != nil {
		return nil, nil, errors.Join(fmt.Errorf("handover: parent stdio is not deadline capable: %w", err), parent.Close(), child.Close())
	}
	return parent, child, nil
}
