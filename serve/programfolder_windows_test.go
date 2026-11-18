package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// programFolderTestOps stands the test's account in for an administrator and
// Everyone for another account: objects are trusted unless foreign names
// them, and the rule keeps the test's control so it can clean up.
func programFolderTestOps(t *testing.T, foreign ...string) oasetup.MachineFolderOps {
	t.Helper()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	user := u.User.Sid.String()
	at := time.Unix(0, 1764158400000000000)
	return oasetup.MachineFolderOps{Owner: user, Sddl: "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user + ")",
		Trusted: func(path, sid string) bool {
			for _, f := range foreign {
				if path == f {
					return false
				}
			}
			// The test's own profile folders grant this account and app
			// containers; Everyone plays the other account.
			return sid != "S-1-1-0"
		},
		Now: func() time.Time { at = at.Add(time.Nanosecond); return at }}
}

// TestRepairProgramFolderGivesAChosenFolderTheMachineRule: a new install
// creates the missing folders on the way and the package's folders with the
// program folder's rule, and its rollback removes them again. A folder on the
// way that another account can delete and that holds other files refuses
// the install, as does a chosen folder holding another account's file, with
// nothing changed. A folder whose tools folder an administrator owns is an
// update: another account's file and a file with a second name in the
// package's folders are moved aside once, the first with the rule, the
// person's own file beside them keeps its access, and a second run only
// reads and names the file with a second name again.
func TestRepairProgramFolderGivesAChosenFolderTheMachineRule(t *testing.T) {
	base := t.TempDir()
	ops := programFolderTestOps(t)
	rule, err := oasetup.NewProgramRule(ops)
	if err != nil {
		t.Fatal(err)
	}

	fresh := filepath.Join(base, "Missing", "Programs", "OpenAbstractions")
	if _, err := oasetup.RepairProgramFolder(fresh, false, oasetup.ProgramFolderVolume, ops); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(base, "Missing"), fresh} {
		if _, dacl := folderSecurity(t, path); dacl != rule.OwnDACL {
			t.Fatalf("%s: %s", path, dacl)
		}
	}
	if _, dacl := folderSecurity(t, filepath.Join(fresh, "tools")); dacl != rule.FolderDACL {
		t.Fatalf("a created package folder: %s", dacl)
	}
	if _, err := oasetup.RollbackProgramFolder(fresh, ops); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(base, "Missing")); !os.IsNotExist(err) {
		t.Fatalf("a rolled-back install left its folders: %v", err)
	}

	weak := filepath.Join(base, "Weak")
	writeFiles(t, filepath.Join(weak, "other.txt"))
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + ops.Owner + ")(A;;SD;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(weak, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := oasetup.RepairProgramFolder(filepath.Join(weak, "OpenAbstractions"), false, oasetup.ProgramFolderVolume, ops); err == nil || !strings.Contains(err.Error(), weak) {
		t.Fatalf("a folder on the way that others can delete: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(weak, "OpenAbstractions")); !os.IsNotExist(err) {
		t.Fatalf("a refused install created its folder: %v", err)
	}

	// A refused new install leaves the folders on the way as they were: an
	// empty folder on the way that others can delete would get the rule.
	open := filepath.Join(base, "Open")
	held := filepath.Join(open, "OpenAbstractions", "theirs.txt")
	writeFiles(t, held)
	if err := windows.SetNamedSecurityInfo(open, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	_, openBefore := folderSecurity(t, open)
	if _, err := oasetup.RepairProgramFolder(filepath.Join(open, "OpenAbstractions"), false, oasetup.ProgramFolderVolume, programFolderTestOps(t, held)); err == nil || !strings.Contains(err.Error(), held) {
		t.Fatalf("a new install beside another account's file under an open folder: %v", err)
	}
	if _, after := folderSecurity(t, open); after != openBefore {
		t.Fatalf("a refused install changed a folder on the way: %s, was %s", after, openBefore)
	}

	// An installed folder on a drive the rule cannot hold on updates with a
	// warning when the installer names the product installed.
	writeFiles(t, filepath.Join(base, "Share", "tools", "openabstractions.exe"))
	notFat := func(string) error { return os.ErrPermission }
	if notes, err := oasetup.RepairProgramFolder(filepath.Join(base, "Share"), true, notFat, programFolderTestOps(t, filepath.Join(base, "Share", "tools"))); err != nil || len(notes) != 1 || !strings.HasPrefix(notes[0], "warning: ") {
		t.Fatalf("an update on a drive without the rule: %v %q", err, notes)
	}
	if _, err := oasetup.RepairProgramFolder(filepath.Join(base, "Share"), false, notFat, programFolderTestOps(t, filepath.Join(base, "Share", "tools"))); err == nil {
		t.Fatal("a foreign tools folder made the folder an installed one")
	}

	dir := filepath.Join(base, "Chosen")
	mine := filepath.Join(dir, "mine.txt")
	planted := filepath.Join(dir, "tools", "planted.dll")
	linked := filepath.Join(dir, "tools", "linked.dll")
	program := filepath.Join(dir, "tools", "openabstractions.exe")
	ops = programFolderTestOps(t, mine, planted)
	writeFiles(t, mine)
	_, before := folderSecurity(t, dir)
	mineBefore := storedDACL(t, mine)
	if _, err := oasetup.RepairProgramFolder(dir, false, oasetup.ProgramFolderVolume, ops); err == nil || !strings.Contains(err.Error(), dir) {
		t.Fatalf("a new install beside another account's file: %v", err)
	}
	if _, after := folderSecurity(t, dir); after != before {
		t.Fatalf("a refused folder changed: %s, was %s", after, before)
	}

	writeFiles(t, program, planted, filepath.Join(base, "elsewhere.dll"))
	if err := os.Link(filepath.Join(base, "elsewhere.dll"), linked); err != nil {
		t.Fatal(err)
	}
	notes, err := oasetup.RepairProgramFolder(dir, false, oasetup.ProgramFolderVolume, ops)
	if err != nil || len(notes) != 2 {
		t.Fatalf("update: %v %q", err, notes)
	}
	if _, dacl := folderSecurity(t, dir); dacl != rule.OwnDACL {
		t.Fatalf("the chosen folder's list: %s", dacl)
	}
	if _, dacl := folderSecurity(t, filepath.Dir(program)); dacl != rule.FolderDACL {
		t.Fatalf("the package's folder: %s", dacl)
	}
	if _, dacl := folderSecurity(t, program); dacl != rule.FileDACL {
		t.Fatalf("the program: %s", dacl)
	}
	if _, dacl := folderSecurity(t, aside(t, filepath.Dir(planted), "planted.dll")); dacl != rule.FileDACL {
		t.Fatalf("a file moved aside: %s", dacl)
	}
	if _, dacl := folderSecurity(t, aside(t, filepath.Dir(linked), "linked.dll")); dacl == rule.FileDACL {
		t.Fatalf("a file with a second name got the rule aside: %s", dacl)
	}
	if _, dacl := folderSecurity(t, filepath.Join(base, "elsewhere.dll")); dacl == rule.FileDACL {
		t.Fatalf("a file with a second name got the rule: %s", dacl)
	}
	if dacl := storedDACL(t, mine); dacl != mineBefore {
		t.Fatalf("the person's file: %s, was %s", dacl, mineBefore)
	}
	if notes, err := oasetup.RepairProgramFolder(dir, false, oasetup.ProgramFolderVolume, ops); err != nil || len(notes) != 1 || !strings.Contains(notes[0], "linked.dll.untrusted-") {
		t.Fatalf("a second run: %v %q", err, notes)
	}
}

// storedDACL is the list stored on path, read raw through a handle on it,
// as Windows checks access with it.
func storedDACL(t *testing.T, path string) string {
	t.Helper()
	h, err := oasetup.OpenAsItself(path, windows.READ_CONTROL)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	get := windows.NewLazySystemDLL("advapi32.dll").NewProc("GetKernelObjectSecurity")
	var need uint32
	get.Call(uintptr(h), uintptr(windows.DACL_SECURITY_INFORMATION), 0, 0, uintptr(unsafe.Pointer(&need)))
	buf := make([]byte, need)
	if ok, _, err := get.Call(uintptr(h), uintptr(windows.DACL_SECURITY_INFORMATION), uintptr(unsafe.Pointer(&buf[0])), uintptr(need), uintptr(unsafe.Pointer(&need))); ok == 0 {
		t.Fatal(err)
	}
	return (*windows.SECURITY_DESCRIPTOR)(unsafe.Pointer(&buf[0])).String()
}
