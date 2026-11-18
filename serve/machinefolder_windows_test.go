package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// squattedOps stands the test's account in for both sides. The folder and
// children it makes play another account's unless trusted names them; the
// folder the repair creates is this account's. The access list keeps this
// account's control, so the test can clean up.
func squattedOps(t *testing.T, trusted func(path string) bool) (oasetup.MachineFolderOps, string) {
	t.Helper()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	user := u.User.Sid.String()
	at := time.Unix(0, 1764158400000000000)
	return oasetup.MachineFolderOps{Owner: user, Sddl: "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + user + ")",
		Trusted: func(path, owner string) bool { return owner == user && trusted(path) },
		Now:     func() time.Time { at = at.Add(time.Nanosecond); return at }}, user
}

func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/d", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %s: %v %s", link, err, out)
	}
}

func folderSecurity(t *testing.T, path string) (owner, dacl string) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	o, _, err := sd.Owner()
	if err != nil {
		t.Fatal(err)
	}
	s := sd.String()
	return o.String(), s[strings.Index(s, "D:"):]
}

// canonicalDACL is sddl's DACL as Windows spells it back, with well-known
// SIDs such as the built-in Administrator's in their short form.
func canonicalDACL(t *testing.T, sddl string) string {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	s := sd.String()
	return s[strings.Index(s, "D:"):]
}

func writeFiles(t *testing.T, paths ...string) {
	t.Helper()
	for _, f := range paths {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// aside is the one entry of folder moved aside from name.
func aside(t *testing.T, folder, name string) string {
	t.Helper()
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), name+".untrusted-") {
			found = append(found, e.Name())
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s moved aside as %v", name, found)
	}
	return filepath.Join(folder, found[0])
}

// TestRepairMachineFolderMovesASquattedFolderAside: a %ProgramData%\abstraction
// another account made before OA was installed is moved aside as itself,
// with what it holds, and a new folder with the installer's owner and access
// list takes its place. A handle the other account kept open on it, which
// could still write its access list, names the moved folder. A junction in
// the folder's place is moved aside as itself; its target is unchanged. A
// missing folder is created (MACHINE-FOLDER-SQUATTED).
func TestRepairMachineFolderMovesASquattedFolderAside(t *testing.T) {
	ops, user := squattedOps(t, func(string) bool { return false })
	base := t.TempDir()
	dir := filepath.Join(base, "abstraction")
	writeFiles(t, filepath.Join(dir, "config.json"), filepath.Join(dir, "sandbox", "accounts", "x"))
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := windows.CreateFile(p, windows.READ_CONTROL|windows.WRITE_DAC, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(kept)
	notes, err := oasetup.RepairMachineFolder(dir, ops)
	if err != nil || len(notes) != 1 || !strings.Contains(notes[0], "is moved aside") {
		t.Fatalf("%v %q", err, notes)
	}
	moved := aside(t, base, "abstraction")
	if _, err := os.Stat(filepath.Join(moved, "config.json")); err != nil {
		t.Fatalf("the moved folder lost what it held: %v", err)
	}
	if owner, dacl := folderSecurity(t, dir); owner != user || dacl != canonicalDACL(t, ops.Sddl) {
		t.Fatalf("the new folder is %s's with %s", owner, dacl)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("the new folder holds %v (%v)", entries, err)
	}
	// The kept handle writes a list that lets everyone change the folder: it
	// reaches the moved folder only.
	open, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetKernelObjectSecurity(kept, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, open); err != nil {
		t.Fatal(err)
	}
	if _, dacl := folderSecurity(t, dir); dacl != canonicalDACL(t, ops.Sddl) {
		t.Fatalf("a kept handle changed the new folder: %s", dacl)
	}
	if _, dacl := folderSecurity(t, moved); !strings.Contains(dacl, ";WD)") {
		t.Fatalf("the kept handle did not name the moved folder: %s", dacl)
	}

	outside := filepath.Join(base, "outside")
	keep := filepath.Join(outside, "keep.txt")
	writeFiles(t, keep)
	linked := filepath.Join(base, "linked")
	makeJunction(t, linked, outside)
	notes, err = oasetup.RepairMachineFolder(linked, ops)
	if err != nil || len(notes) != 1 {
		t.Fatalf("%v %q", err, notes)
	}
	aside(t, base, "linked")
	info, err := os.Lstat(linked)
	if err != nil || !info.IsDir() || info.Mode()&(os.ModeIrregular|os.ModeSymlink) != 0 {
		t.Fatalf("the new folder: %v %v", info, err)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "x" {
		t.Fatalf("the junction's target: %q %v", data, err)
	}

	fresh := filepath.Join(base, "fresh")
	if notes, err := oasetup.RepairMachineFolder(fresh, ops); err != nil || len(notes) != 0 {
		t.Fatalf("a missing folder: %v %q", err, notes)
	}
	if owner, dacl := folderSecurity(t, fresh); owner != user || dacl != canonicalDACL(t, ops.Sddl) {
		t.Fatalf("the created folder is %s's with %s", owner, dacl)
	}
}

// TestRepairMachineFolderKeepsAnAdministratorsFolder: an administrator's
// folder keeps its place and owner and gets the installer's access list.
// Each child no administrator owns, a junction included, is moved aside as
// itself; an administrator's child stays. A foreign child held open without
// FILE_SHARE_DELETE cannot be moved aside and fails the repair, naming it.
// A second run changes nothing (MACHINE-FOLDER-SQUATTED).
func TestRepairMachineFolderKeepsAnAdministratorsFolder(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "abstraction")
	admins := filepath.Join(dir, "upgrade-v1")
	ops, user := squattedOps(t, func(path string) bool { return path == dir || path == admins })
	outside := filepath.Join(base, "outside")
	keep := filepath.Join(outside, "keep.txt")
	writeFiles(t, keep, filepath.Join(dir, "config.json"), filepath.Join(admins, "installer-actions.txt"), filepath.Join(dir, "held.txt"))
	makeJunction(t, filepath.Join(dir, "sandbox"), outside)
	notes, err := oasetup.RepairMachineFolder(dir, ops)
	if err != nil || len(notes) != 3 {
		t.Fatalf("%v %q", err, notes)
	}
	for _, name := range []string{"config.json", "sandbox", "held.txt"} {
		aside(t, dir, name)
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s stayed: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(admins, "installer-actions.txt")); err != nil {
		t.Fatalf("the administrator's child: %v", err)
	}
	if owner, dacl := folderSecurity(t, dir); owner != user || dacl != canonicalDACL(t, ops.Sddl) {
		t.Fatalf("the folder is %s's with %s", owner, dacl)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "x" {
		t.Fatalf("the junction's target: %q %v", data, err)
	}
	if notes, err := oasetup.RepairMachineFolder(dir, ops); err != nil || len(notes) != 0 {
		t.Fatalf("a second run: %v %q", err, notes)
	}

	held := filepath.Join(dir, "held-again.txt")
	writeFiles(t, held)
	p, err := windows.UTF16PtrFromString(held)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = oasetup.RepairMachineFolder(dir, ops)
	windows.CloseHandle(h)
	if err == nil || !strings.Contains(err.Error(), held) {
		t.Fatalf("a held foreign child: %v", err)
	}
	if _, err := os.Stat(held); err != nil {
		t.Fatalf("the held child: %v", err)
	}
}
