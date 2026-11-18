//go:build !windows

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"golang.org/x/sys/unix"
)

func devAccount() string { return strconv.Itoa(os.Getuid()) }

// giveFolderToRoot makes the folder at path owned by root:wheel with mode
// 0755. It opens the folder itself and refuses a link at its name, so the
// owner and mode change only that folder.
func giveFolderToRoot(path string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%s is a link, a file or unreadable: %w", path, err)
	}
	defer unix.Close(fd)
	if err := unix.Fchown(fd, 0, 0); err != nil {
		return err
	}
	return unix.Fchmod(fd, 0o755)
}

// consumeDevHandover reads path through a descriptor that refuses a link,
// at most one entry and a byte, hands the bytes to use and removes the file
// when use succeeds. It opens the file within a descriptor of its folder
// and removes the name from that same folder after checking the name still
// holds the file it read, so a folder renamed or replaced meanwhile changes
// nothing it removes.
func consumeDevHandover(path string, use func([]byte) error) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("the entry file's folder: %w", err)
	}
	defer dir.Close()
	dirfd, base := int(dir.Fd()), filepath.Base(path)
	fd, err := unix.Openat(dirfd, base, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("the entry file: %w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var held unix.Stat_t
	if err := unix.Fstat(fd, &held); err != nil || held.Mode&unix.S_IFMT != unix.S_IFREG {
		return errors.New("the entry file is not a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, identity.MaxDevTrustEntryBytes+1))
	if err != nil {
		return err
	}
	if err := use(raw); err != nil {
		return err
	}
	var now unix.Stat_t
	if err := unix.Fstatat(dirfd, base, &now, unix.AT_SYMLINK_NOFOLLOW); err != nil || now.Dev != held.Dev || now.Ino != held.Ino {
		return errors.New("the entry file changed while it was read")
	}
	return unix.Unlinkat(dirfd, base, 0)
}

func ensureDevTrustFolder(folder string) (func(), error) {
	return func() {}, ensureRootDevTrustFolder(folder)
}

func holdDevTrustFolder(string) (func(), error) { return func() {}, nil }

func ensureRootDevTrustFolder(folder string) error {
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	if devTrustFolderCheck(folder) == nil {
		return nil
	}
	if err := giveFolderToRoot(folder); err != nil {
		return fmt.Errorf("the trust list folder %s is not administrator-only and could not be repaired: %w", folder, err)
	}
	if err := devTrustFolderCheck(folder); err != nil {
		return fmt.Errorf("the trust list folder %s is not administrator-only: %w", folder, err)
	}
	return nil
}

// devTrustFolderCheck is the check the list reader applies to the folder.
// Tests replace it.
var devTrustFolderCheck = func(folder string) error {
	return trustedpath.CheckFolderWithin(folder, trustedpath.MachineOwners())
}

// shellQuote is s as one POSIX shell word.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
