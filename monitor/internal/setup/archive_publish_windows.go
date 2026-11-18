package setup

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/recordfile"
	"golang.org/x/sys/windows"
)

func publishArchiveDirectory(ctx context.Context, stage, destination, original string) error {
	return publishWindowsArchiveDirectory(ctx, stage, destination, original, renameReplacementNoReplace)
}

// A reader of any staged member can briefly block a directory rename.
// Keep the exact directory open without delete sharing and publish it relative
// to the held parent, using the same no-replace rename as a helper image.
func publishWindowsArchiveDirectory(ctx context.Context, stage, destination, original string, move func(*os.File, fileid.Handle, string) error) (err error) {
	if filepath.Dir(stage) != filepath.Dir(destination) {
		return errors.New("setup archive: stage and destination must share a parent")
	}
	committed := false
	noteClose := func(closeErr error) {
		if closeErr == nil {
			return
		}
		if committed {
			slog.Warn("release published stage custody: {cause}", "component", "setup archive", "cause", closeErr)
			return
		}
		err = errors.Join(err, closeErr)
	}
	directory, err := programfiles.HoldDirectory(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer func() { noteClose(directory.Release()) }()
	parent, err := fileid.Open(ctx, fileid.Self, filepath.Dir(destination), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return err
	}
	defer func() { noteClose(parent.Close()) }()
	owned, err := openArchiveStage(parent, filepath.Base(stage), original)
	if err != nil {
		return err
	}
	defer func() { noteClose(owned.Close()) }()
	// A scanner reading a staged member refuses the move for a moment; the
	// move is tried again within the caller's deadline.
	err = recordfile.RetryHeld(ctx, destination, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := absent(destination); err != nil {
			return err
		}
		err := move(owned, parent, filepath.Base(destination))
		if err == nil {
			return nil
		}
		var status windows.NTStatus
		if errors.As(err, &status) {
			err = status.Errno()
		}
		return &os.LinkError{Op: "rename", Old: stage, New: destination, Err: err}
	})
	committed = err == nil
	return err
}

// renameArchiveOutput moves an extracted tree to its absent destination. A
// real-time scanner reading a member it has just seen can refuse the
// directory rename for a moment with access denied or a sharing violation.
// The move is tried again until it succeeds, the destination appears or ctx,
// which carries the caller's timeout, ends.
func renameArchiveOutput(ctx context.Context, output, destination string) error {
	return recordfile.RetryHeld(ctx, destination, func() error {
		if err := absent(destination); err != nil {
			return err
		}
		return os.Rename(output, destination)
	})
}

func openArchiveStage(parent fileid.Handle, name, original string) (*os.File, error) {
	wide, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	attributes := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(parent.File().Fd()), ObjectName: wide}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	var handle windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&handle, windows.GENERIC_READ|windows.DELETE|windows.SYNCHRONIZE, &attributes, &status,
		nil, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.FILE_OPEN,
		windows.FILE_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), name)
	current, err := fileid.FileKeyOf(file)
	if err == nil && current != original {
		err = errors.New("setup archive: staging directory changed before publication")
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

// Clean only the original stage. Its held directory blocks replacement;
// os.Root confines removal to that directory, including nested entries.
func cleanArchiveStage(stage, original string) {
	if err := removeOwnedArchiveStage(stage, original); err != nil {
		slog.Warn("retained stage after cleanup could not be confirmed: {cause}", "component", "setup archive", "cause", err)
	}
}

func removeOwnedArchiveStage(stage, original string) error {
	directory, err := programfiles.HoldDirectory(filepath.Dir(stage))
	if err != nil {
		return err
	}
	defer directory.Release()
	parent, err := fileid.Open(context.Background(), fileid.Self, filepath.Dir(stage), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return err
	}
	defer parent.Close()
	owned, err := openArchiveStage(parent, filepath.Base(stage), original)
	if err != nil {
		return err
	}
	defer owned.Close()
	entries, err := owned.ReadDir(-1)
	if err != nil {
		return err
	}
	rootParent, err := os.OpenRoot(filepath.Dir(stage))
	if err != nil {
		return err
	}
	defer rootParent.Close()
	root, err := rootParent.OpenRoot(filepath.Base(stage))
	if err != nil {
		return err
	}
	defer root.Close()
	for _, entry := range entries {
		if err := root.RemoveAll(entry.Name()); err != nil {
			return err
		}
	}
	remove := byte(1)
	var status windows.IO_STATUS_BLOCK
	return windows.NtSetInformationFile(windows.Handle(owned.Fd()), &status, &remove, 1, windows.FileDispositionInformation)
}

// renameReplacementNoReplace renames the held file to name in the held parent
// directory and fails when name exists.
func renameReplacementNoReplace(file *os.File, parent fileid.Handle, name string) error {
	if err := fileid.SafeName(name); err != nil {
		return err
	}
	wide, err := windows.UTF16FromString(name)
	if err != nil {
		return err
	}
	info := struct {
		Flags  uint32
		Root   windows.Handle
		Length uint32
		Name   [windows.MAX_LONG_PATH]uint16
	}{Root: windows.Handle(parent.File().Fd()), Length: uint32((len(wide) - 1) * 2)}
	if len(wide) > len(info.Name) {
		return errors.New("helper replacement name exceeds bound")
	}
	copy(info.Name[:], wide)
	var status windows.IO_STATUS_BLOCK
	return windows.NtSetInformationFile(windows.Handle(file.Fd()), &status, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), windows.FileRenameInformation)
}
