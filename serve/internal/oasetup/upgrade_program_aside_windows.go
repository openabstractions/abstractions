package oasetup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"golang.org/x/sys/windows"
)

// Only the predecessor roster can authorize a move. Its data comes from
// earlier admitted core packages, independently of the incoming package.
type UpgradeProgramOrigins map[string]map[string]struct{}

func StageUpgradeProgram(tools *os.File, name string, record *UpgradeExclusion, mover ProcessIdentity,
	ledger UpgradeProgramLedger, earlier UpgradeProgramOrigins, admit func() error) (err error) {
	if mover.PID == 0 || mover.Created <= 0 {
		return errors.New("program mover occurrence is unavailable")
	}
	if err := admit(); err != nil {
		return err
	}
	source, entry, err := OpenUpgradeProgramImage(tools, name, ledger.Scope, true)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, source.Close()) }()
	if _, ok := earlier[name][entry.Digest]; !ok {
		return errors.New("program bytes do not match an earlier core package")
	}
	nameOfRecord := UpgradeAsideName(record)
	proof, err := ledger.Load(nameOfRecord)
	if err != nil {
		return err
	}
	if proof != nil && (proof.Installer != record.Installer || proof.Mover != mover ||
		!proof.Begun.Equal(record.Begun) || proof.Committed) {
		return errors.New("program move does not match the recorded upgrade")
	}
	root, aside, err := holdUpgradeProgramAside(tools, nameOfRecord, ledger.Scope, proof == nil, admit)
	if err != nil {
		return err
	}
	defer root.Close()
	defer aside.Close()
	keys, err := upgradeProgramDirectoryKeys(tools, root, aside)
	if err != nil {
		return err
	}
	if proof == nil {
		proof = &UpgradeProgramProof{
			Version: 2, Scope: ledger.Scope, Record: nameOfRecord,
			Installer: record.Installer, Mover: mover, Begun: record.Begun.UTC(),
			Tools: keys[0], Root: keys[1], Aside: keys[2], Programs: make(map[string]UpgradeProgramEntry),
		}
	}
	if !proof.hasDirectories(keys) {
		return errors.New("program move directories changed")
	}
	if old, present := proof.Programs[name]; present && old != entry {
		return errors.New("program changed after recording custody")
	}
	proof.Programs[name] = entry
	if err := admit(); err != nil {
		return err
	}
	if err := ledger.Store(proof); err != nil {
		return err
	}
	if err := admit(); err != nil {
		return err
	}
	return renameUpgradeLibrary(source, aside, name, false)
}

func holdUpgradeProgramAside(tools *os.File, record, scope string, create bool, admit func() error) (*os.File, *os.File, error) {
	if !validUpgradeAsideRecord(record) {
		return nil, nil, errors.New("invalid program aside record name")
	}
	rootMode, asideMode := uint32(windows.FILE_OPEN), uint32(windows.FILE_OPEN)
	if create {
		if err := admit(); err != nil {
			return nil, nil, err
		}
		rootMode = windows.FILE_OPEN_IF
		// A directory already there without an exact record has no custody.
		asideMode = windows.FILE_CREATE
	}
	root, err := openUpgradeProgramFolder(tools, UpgradeProgramAsideFolder, scope, rootMode, false)
	if err != nil {
		return nil, nil, err
	}
	if create {
		if err := admit(); err != nil {
			return nil, nil, errors.Join(err, root.Close())
		}
	}
	aside, err := openUpgradeProgramFolder(root, record, scope, asideMode, false)
	if err != nil {
		return nil, nil, errors.Join(err, root.Close())
	}
	return root, aside, nil
}

// Open or create exactly one folder under the retained parent. Creating the
// record folder and retaining its first handle are one native operation.
func openUpgradeProgramFolder(parent *os.File, name, scope string, disposition uint32, removing bool) (*os.File, error) {
	if err := fileid.SafeName(name); err != nil {
		return nil, err
	}
	leaf, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	object := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(parent.Fd()), ObjectName: leaf, Attributes: windows.OBJ_CASE_INSENSITIVE}
	object.Length = uint32(unsafe.Sizeof(object))
	access := uint32(windows.FILE_LIST_DIRECTORY | windows.FILE_TRAVERSE | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE)
	if scope == "machine" {
		access |= windows.READ_CONTROL
	}
	if removing {
		access |= windows.DELETE
	}
	var handle windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&handle, access, &object, &status, nil, windows.FILE_ATTRIBUTE_NORMAL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, disposition,
		windows.FILE_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	runtime.KeepAlive(parent)
	if err != nil {
		return nil, upgradeProgramNativeError(err)
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return nil, errors.Join(err, windows.CloseHandle(handle))
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return nil, errors.Join(errors.New("expected an ordinary program aside folder"), windows.CloseHandle(handle))
	}
	if scope == "machine" {
		if err := trustedpath.CheckHandle(handle, true, trustedpath.MachineOwners()); err != nil {
			return nil, errors.Join(err, windows.CloseHandle(handle))
		}
	}
	return os.NewFile(uintptr(handle), filepath.Join(parent.Name(), name)), nil
}

func upgradeProgramDirectoryKeys(tools, root, aside *os.File) ([3]string, error) {
	var keys [3]string
	for i, folder := range [...]*os.File{tools, root, aside} {
		key, err := fileid.FileKeyOf(folder)
		if err != nil {
			return [3]string{}, err
		}
		keys[i] = key
	}
	return keys, nil
}

func (p *UpgradeProgramProof) hasDirectories(keys [3]string) bool {
	return keys == [3]string{p.Tools, p.Root, p.Aside}
}

func upgradeProgramNativeError(err error) error {
	var native windows.NTStatus
	if errors.As(err, &native) {
		return native.Errno()
	}
	return err
}
