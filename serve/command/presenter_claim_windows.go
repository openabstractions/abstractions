//go:build windows

package command

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

// ClaimOwner says whose a presenter claim is.
type ClaimOwner int

const (
	// ClaimAbsent: no object of that name exists in this session.
	ClaimAbsent ClaimOwner = iota
	// ClaimOwn: this account owns the object.
	ClaimOwn
	// ClaimForeign: another account owns the object.
	ClaimForeign
	// ClaimUnreadable: the object exists and its owner cannot be read.
	ClaimUnreadable
)

func (o ClaimOwner) String() string {
	switch o {
	case ClaimAbsent:
		return "absent"
	case ClaimOwn:
		return "own"
	case ClaimForeign:
		return "another account's"
	default:
		return "of an unreadable owner"
	}
}

// CurrentAccount is this process's account SID in string form.
func CurrentAccount() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("read this account: %w", err)
	}
	return user.User.Sid.String(), nil
}

// CreateClaim creates and holds the named claim, owned by this process's
// user: an elevated or administrator token's default owner is the
// Administrators group, which every administrator account shares. This
// account has full access; every account may read the owner and wait on it.
// An existing claim returns no handle and windows.ERROR_ALREADY_EXISTS, or
// windows.ERROR_ACCESS_DENIED when this account may not open it.
func CreateClaim(name string) (windows.Handle, error) {
	account, err := CurrentAccount()
	if err != nil {
		return 0, err
	}
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf("O:%sD:(A;;GA;;;%s)(A;;GA;;;SY)(A;;0x120000;;;WD)", account, account))
	if err != nil {
		return 0, fmt.Errorf("claim security: %w", err)
	}
	object, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	handle, err := windows.CreateMutex(&attributes, false, object)
	if err != nil {
		if handle != 0 {
			windows.CloseHandle(handle)
		}
		return 0, err
	}
	return handle, nil
}

// ReadClaimOwner opens the named object without holding it and compares its
// owner with this process's user. A claim owned by a group, as an older
// program's in an administrator's token, reads as another account's.
func ReadClaimOwner(name string) ClaimOwner {
	object, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return ClaimUnreadable
	}
	handle, err := windows.OpenMutex(windows.READ_CONTROL|windows.SYNCHRONIZE, false, object)
	switch {
	case errors.Is(err, windows.ERROR_FILE_NOT_FOUND):
		return ClaimAbsent
	case err != nil:
		return ClaimUnreadable
	}
	defer windows.CloseHandle(handle)
	sd, err := windows.GetSecurityInfo(handle, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return ClaimUnreadable
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return ClaimUnreadable
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return ClaimUnreadable
	}
	return claimOwnerOf(owner, user.User.Sid)
}

// claimOwnerOf compares a claim's owner with this account's user SID only.
func claimOwnerOf(owner, user *windows.SID) ClaimOwner {
	if owner == nil || user == nil {
		return ClaimUnreadable
	}
	if windows.EqualSid(owner, user) {
		return ClaimOwn
	}
	return ClaimForeign
}

// AccountProcesses opens, for waiting, the other processes of this account
// in this session that run program, up to the 64 handles one wait takes. The
// image file name only narrows the list; the full image path decides, by
// identity.SameSubjectProgram, so a program of the same name in another
// folder is not one of them. A process whose image path cannot be read is
// left out. The caller closes the handles.
func AccountProcesses(program string) []windows.Handle {
	image := strings.ToLower(filepath.Base(program))
	var session uint32
	if windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session) != nil {
		return nil
	}
	account, err := CurrentAccount()
	if err != nil {
		return nil
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var handles []windows.Handle
	for err = windows.Process32First(snapshot, &entry); err == nil && len(handles) < maximumWaitObjects; err = windows.Process32Next(snapshot, &entry) {
		pid := entry.ProcessID
		if pid == windows.GetCurrentProcessId() || strings.ToLower(windows.UTF16ToString(entry.ExeFile[:])) != image {
			continue
		}
		var theirs uint32
		if windows.ProcessIdToSessionId(pid, &theirs) != nil || theirs != session {
			continue
		}
		h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			continue
		}
		var token windows.Token
		if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token) != nil {
			windows.CloseHandle(h)
			continue
		}
		user, err := token.GetTokenUser()
		token.Close()
		if err != nil || user.User.Sid.String() != account || !runsProgram(h, program) {
			windows.CloseHandle(h)
			continue
		}
		handles = append(handles, h)
	}
	return handles
}

// runsProgram reports whether the process h runs program, by its full image
// path. An image path that cannot be read answers false.
func runsProgram(h windows.Handle, program string) bool {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) != nil {
		return false
	}
	return identity.SameSubjectProgram(windows.UTF16ToString(buf[:size]), program)
}

// maximumWaitObjects is MAXIMUM_WAIT_OBJECTS.
const maximumWaitObjects = 64
