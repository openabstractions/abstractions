//go:build oa_identitytest && linux

package main

import (
	"encoding/binary"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"golang.org/x/sys/unix"
)

// chainFolder makes a folder under the person's home with mode, holding the
// helper with helperMode, and is the helper's path. Folders are made under
// the home so the chain above them is the account's real one: a root-owned
// /home and the person's home folder.
func chainFolder(t *testing.T, mode, helperMode os.FileMode) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	outer, err := os.MkdirTemp(home, "oa-chain-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outer, 0o700); _ = os.RemoveAll(outer) })
	dir := filepath.Join(outer, "integration")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	program := copyHelper(t, dir, helperMode)
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
	return program
}

// sharedGroupDatabases makes the person's own group a shared one: the group
// database lists another member in it.
func sharedGroupDatabases(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	uid := strconv.Itoa(os.Geteuid())
	gid := strconv.Itoa(os.Getegid())
	group := filepath.Join(dir, "group")
	passwd := filepath.Join(dir, "passwd")
	if err := os.WriteFile(group, []byte("users:x:"+gid+":person,someone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(passwd, []byte("person:x:"+uid+":"+gid+"::/home/person:/bin/sh\nsomeone:x:4242:4242::/home/someone:/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	privatedir.IdentityTestAccountDatabases(t, group, passwd)
}

// setGroupWriteACL gives path an access ACL with a named entry for another
// account and a mask that allows writing.
func setGroupWriteACL(t *testing.T, path string) {
	t.Helper()
	const (
		userObj, user, groupObj, mask, other = 0x01, 0x02, 0x04, 0x10, 0x20
		undefined                            = 0xffffffff
	)
	entry := func(tag, perm uint16, id uint32) []byte {
		b := make([]byte, 8)
		binary.LittleEndian.PutUint16(b[0:], tag)
		binary.LittleEndian.PutUint16(b[2:], perm)
		binary.LittleEndian.PutUint32(b[4:], id)
		return b
	}
	acl := []byte{2, 0, 0, 0}
	acl = append(acl, entry(userObj, 7, undefined)...)
	acl = append(acl, entry(user, 7, 4242)...)
	acl = append(acl, entry(groupObj, 5, undefined)...)
	acl = append(acl, entry(mask, 7, undefined)...)
	acl = append(acl, entry(other, 5, undefined)...)
	if err := unix.Setxattr(path, "system.posix_acl_access", acl, 0); err != nil {
		t.Skipf("this file system takes no ACL: %v", err)
	}
}

func refusedStart(t *testing.T, program, folder string) {
	t.Helper()
	note := filepath.Join(t.TempDir(), "note")
	s, _, err := startOwnedLinuxHelper(testContext(t), program, note)
	if err == nil {
		_ = s.Close()
		t.Fatalf("the helper %s started", program)
	}
	if !strings.Contains(err.Error(), "writable by another account") || !strings.Contains(err.Error(), folder) {
		t.Fatalf("err = %v, want the check and the folder %s named", err, folder)
	}
	if _, statErr := os.Stat(note); statErr == nil {
		t.Fatal("the refused helper ran")
	}
}

func acceptedStart(t *testing.T, program string) {
	t.Helper()
	note := filepath.Join(t.TempDir(), "note")
	s, _, err := startOwnedLinuxHelper(testContext(t), program, note)
	if err != nil {
		t.Fatalf("the helper %s was refused: %v", program, err)
	}
	if waitNote(testContext(t), note) <= 0 {
		t.Fatal("the helper never ran")
	}
	_ = s.Close()
}

// TestLinuxOwnedLaunchRefusesFolderWritableByOthers: a helper whose folder
// another account may change does not start, and the error names the
// folder: a folder everyone may write, a 0775 folder whose group is shared,
// and a folder whose ACL lets another account write.
func TestLinuxOwnedLaunchRefusesFolderWritableByOthers(t *testing.T) {
	t.Run("0777 folder", func(t *testing.T) {
		program := chainFolder(t, 0o777, 0o700)
		refusedStart(t, program, filepath.Dir(program))
	})
	t.Run("0775 folder of a shared group", func(t *testing.T) {
		sharedGroupDatabases(t)
		program := chainFolder(t, 0o775, 0o700)
		refusedStart(t, program, filepath.Dir(program))
	})
	t.Run("0775 helper of a shared group", func(t *testing.T) {
		sharedGroupDatabases(t)
		program := chainFolder(t, 0o755, 0o775)
		refusedStart(t, program, program)
	})
	t.Run("a group that is not listed", func(t *testing.T) {
		dir := t.TempDir()
		empty := filepath.Join(dir, "empty")
		if err := os.WriteFile(empty, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		privatedir.IdentityTestAccountDatabases(t, empty, empty)
		program := chainFolder(t, 0o775, 0o700)
		refusedStart(t, program, filepath.Dir(program))
	})
	t.Run("ACL lets another account write", func(t *testing.T) {
		program := chainFolder(t, 0o755, 0o700)
		setGroupWriteACL(t, filepath.Dir(program))
		refusedStart(t, program, filepath.Dir(program))
	})
}

// TestLinuxOwnedLaunchAcceptsPrivateGroupUmask002: the setups that keep
// working each start: umask 022 (folder and helper 0755), umask 002 with a
// user private group (folder and helper 0775, group the person), the home
// folder's modes 0700, 0750 and 0755 under a root-owned /home, and a sticky
// world-writable folder above a folder of the person's.
func TestLinuxOwnedLaunchAcceptsPrivateGroupUmask002(t *testing.T) {
	if !privatedir.PersonalGroup(os.Getegid()) {
		t.Skipf("group %d is not this account's own group here", os.Getegid())
	}
	t.Run("umask 022", func(t *testing.T) {
		acceptedStart(t, chainFolder(t, 0o755, 0o755))
	})
	t.Run("umask 002 with a user private group", func(t *testing.T) {
		acceptedStart(t, chainFolder(t, 0o775, 0o775))
	})
	for _, mode := range []os.FileMode{0o700, 0o750, 0o755} {
		t.Run("home folder "+strconv.FormatUint(uint64(mode), 8), func(t *testing.T) {
			program := chainFolder(t, 0o755, 0o755)
			// The folder above the helper's stands for a home folder.
			outer := filepath.Dir(filepath.Dir(program))
			if err := os.Chmod(outer, mode); err != nil {
				t.Fatal(err)
			}
			acceptedStart(t, program)
		})
	}
	t.Run("sticky folder above the person's folder", func(t *testing.T) {
		program := chainFolder(t, 0o700, 0o700)
		outer := filepath.Dir(filepath.Dir(program))
		if err := os.Chmod(outer, os.ModeSticky|0o777); err != nil {
			t.Fatal(err)
		}
		acceptedStart(t, program)
	})
}

// TestLinuxOwnedLaunchRefusesHelperWritableByOthers: a pinned helper a
// shared group may write is refused before anything starts.
func TestLinuxOwnedLaunchRefusesHelperWritableByOthers(t *testing.T) {
	sharedGroupDatabases(t)
	ctx := testContext(t)
	dir := t.TempDir()
	program := copyHelper(t, dir, 0o770)
	note := filepath.Join(dir, "note")
	var logged strings.Builder
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s, _, err := startOwnedLinuxHelper(ctx, program, note)
	if err == nil {
		_ = s.Close()
		t.Fatal("a helper writable by its group started")
	}
	if !strings.Contains(err.Error(), "writable by another account") {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(note); statErr == nil {
		t.Fatal("the refused helper ran")
	}
	if line := logged.String(); !strings.Contains(line, "refused fixture helper "+program) || !strings.Contains(line, ": writable by another account: ") || strings.Count(line, "\n") != 1 {
		t.Fatalf("log = %q, want one line naming the app, program and check", line)
	}
}
