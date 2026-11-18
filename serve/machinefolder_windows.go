package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"
)

// %ProgramData%\abstraction is the machine folder: the machine config file,
// the upgrade records and the machine sandbox folder live in it.
// C:\ProgramData lets every account create a subfolder there, which its
// creator owns and controls (MachineConfigFolderAcl in
// installer/abstraction.wxs). A folder another account made before OA was
// installed failed every machine install. Before Windows Installer creates
// its folders, a per-machine install runs `service repair-machine-folder` as
// LocalSystem (MACHINE-FOLDER-SQUATTED):
//
//   - a missing folder is created, owned by Administrators, with the
//     installer's access list;
//   - anything else at the name that is not a plain folder SYSTEM or
//     Administrators own (a folder another account made, a link, a file) is
//     moved aside as itself to <name>.untrusted-<time> and the folder is
//     created. A handle its maker kept open, which may still change its
//     access list, then names the moved object; nothing in it was trusted;
//   - an administrator's folder keeps its owner, its own access list becomes
//     the installer's, and each child no administrator owns is moved aside
//     to <name>.untrusted-<time>. A child that cannot be moved aside fails the
//     repair.
//
// Nothing is deleted and no link is followed: every object is opened or
// renamed as itself.

// machineFolderOps are the repair's choices; tests replace them.
type machineFolderOps struct {
	// owner is the SID a created folder gets.
	owner string
	// sddl is the folder's access list.
	sddl string
	// trusted reports whether the object at path, which owner owns, keeps
	// its place; SYSTEM's and Administrators' objects do.
	trusted func(path, owner string) bool
	now     func() time.Time
}

// machineFolderAttempts bounds how often something is put at the name while
// the folder is repaired.
const machineFolderAttempts = 3

func administrativeOwnerSID(_, owner string) bool {
	return owner == "S-1-5-18" || owner == "S-1-5-32-544"
}

// machineDataFolder is %ProgramData%\abstraction, as the machine's registry
// records ProgramData.
func machineDataFolder() (string, error) {
	data, err := layout.ProgramData()
	if err != nil {
		return "", err
	}
	return filepath.Join(data, "abstraction"), nil
}

// pruneMachineFolder removes the machine folder while it is empty.
func pruneMachineFolder() error {
	dir, err := machineDataFolder()
	if err != nil {
		return err
	}
	return removeEmptyFolders(dir)
}

// repairMachineFolderCommand runs the repair on %ProgramData%\abstraction as
// the machine's registry records ProgramData. Each change is printed and
// named in installer-actions.txt.
func repairMachineFolderCommand(output io.Writer) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("repair-machine-folder: an administrator token is required")
	}
	dir, err := machineDataFolder()
	if err != nil {
		return err
	}
	enablePrivileges("SeBackupPrivilege", "SeRestorePrivilege", "SeTakeOwnershipPrivilege")
	notes, err := repairMachineFolder(dir, machineFolderOps{owner: "S-1-5-32-544", sddl: machineUpgradeSDDL, trusted: administrativeOwnerSID, now: time.Now})
	for _, note := range notes {
		recordInstallerNote(installerActionsPath, "machine", "service repair-machine-folder", note, time.Now())
		if perr := printLine(output, note); perr != nil {
			return errors.Join(err, perr)
		}
	}
	if err == nil && len(notes) == 0 {
		return printLine(output, dir+" is Administrators' folder")
	}
	return err
}

// repairMachineFolder makes dir a plain folder that a trusted owner owns,
// with ops.sddl as its own access list, and moves aside each child no
// trusted owner owns. notes name each change.
func repairMachineFolder(dir string, ops machineFolderOps) (notes []string, err error) {
	sd, err := windows.SecurityDescriptorFromString("O:" + ops.owner + ops.sddl)
	if err != nil {
		return nil, err
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return nil, err
	}
	for range machineFolderAttempts {
		sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
		err := windows.CreateDirectory(p, sa)
		if err == nil {
			return notes, nil
		}
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return notes, fmt.Errorf("create %s: %w", dir, err)
		}
		done, more, err := repairExistingMachineFolder(dir, sd, ops)
		notes = append(notes, more...)
		if err != nil || done {
			return notes, err
		}
	}
	return notes, fmt.Errorf("%s was replaced %d times while it was repaired", dir, machineFolderAttempts)
}

// repairExistingMachineFolder repairs the object at dir. It reports done
// false when it moved that object aside, or found nothing, so the folder is
// created next.
func repairExistingMachineFolder(dir string, sd *windows.SECURITY_DESCRIPTOR, ops machineFolderOps) (done bool, notes []string, err error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return false, nil, err
	}
	// No data access: another program's share mode cannot refuse this open.
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, fmt.Errorf("open %s: %w", dir, err)
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return false, nil, fmt.Errorf("read %s: %w", dir, err)
	}
	owner, err := handleOwner(h)
	if err != nil {
		return false, nil, fmt.Errorf("read the owner of %s: %w", dir, err)
	}
	plain := info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 && info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if !plain || !ops.trusted(dir, owner) {
		// MoveFileEx renames a link itself. The object moves with every
		// handle open on it, so a handle its maker kept cannot reach the
		// folder created next.
		aside := fmt.Sprintf("%s.untrusted-%d", dir, ops.now().UnixNano())
		if err := moveFile(dir, aside, 0); err != nil {
			return false, nil, fmt.Errorf("move %s, which %s made, aside: %w", dir, owner, err)
		}
		return false, []string{fmt.Sprintf("%s, which %s made, is moved aside to %s; a new folder takes its place", dir, owner, aside)}, nil
	}
	// An administrator's folder: no other account can put anything at its
	// name, and the second open reaches the object judged. Its own list is
	// written; nothing propagates into what it holds.
	w, err := windows.CreateFile(p, windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false, nil, fmt.Errorf("open %s to set its access list: %w", dir, err)
	}
	err = windows.SetKernelObjectSecurity(w, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, sd)
	windows.CloseHandle(w)
	if err != nil {
		return false, nil, fmt.Errorf("set the access list of %s: %w", dir, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		// Only an administrator can add to the folder now; what it may hold
		// from before stays unjudged.
		return true, []string{fmt.Sprintf("%s could not be listed; its children were not judged: %v", dir, err)}, nil
	}
	var stays []error
	for _, e := range entries {
		if strings.Contains(e.Name(), ".untrusted-") {
			continue
		}
		note, err := moveAsideForeignChild(dir, e.Name(), ops)
		if note != "" {
			notes = append(notes, note)
		}
		if err != nil {
			stays = append(stays, err)
		}
	}
	return true, notes, errors.Join(stays...)
}

// moveAsideForeignChild moves the child name of dir aside when no trusted
// owner owns it, renaming the child itself. It returns a note for a child
// it moved, and an error for one it could not judge or move.
func moveAsideForeignChild(dir, name string, ops machineFolderOps) (string, error) {
	path := dir + `\` + name
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	// No data access: another program's share mode cannot refuse this open.
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return "", fmt.Errorf("%s could not be judged: %w", path, err)
	}
	owner, err := handleOwner(h)
	windows.CloseHandle(h)
	if err != nil {
		return "", fmt.Errorf("%s could not be judged: %w", path, err)
	}
	if ops.trusted(path, owner) {
		return "", nil
	}
	// Only an administrator can change the folder's entries now: the name
	// still holds the object judged. MoveFileEx renames a link itself.
	aside := fmt.Sprintf("%s.untrusted-%d", path, ops.now().UnixNano())
	if err := moveFile(path, aside, 0); err != nil {
		return "", fmt.Errorf("%s, which %s made, could not be moved aside: %w", path, owner, err)
	}
	return fmt.Sprintf("%s, which %s made, is moved aside to %s", path, owner, aside), nil
}

// handleOwner is the owner SID of the object h is open on.
func handleOwner(h windows.Handle) (string, error) {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return "", err
	}
	if owner == nil {
		return "", errors.New("no owner")
	}
	return owner.String(), nil
}

// enablePrivileges enables each named privilege this process's token holds.
// A token without one keeps the rights it has.
func enablePrivileges(names ...string) {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		return
	}
	defer token.Close()
	for _, name := range names {
		var luid windows.LUID
		n, err := windows.UTF16PtrFromString(name)
		if err != nil || windows.LookupPrivilegeValue(nil, n, &luid) != nil {
			continue
		}
		privileges := windows.Tokenprivileges{PrivilegeCount: 1}
		privileges.Privileges[0] = windows.LUIDAndAttributes{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}
		//unchecked: a token that lacks the privilege keeps the rights it has; the repair reports what it cannot open
		windows.AdjustTokenPrivileges(token, false, &privileges, 0, nil, nil)
	}
}
