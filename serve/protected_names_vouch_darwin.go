package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
)

// runtimeInstallFolders names the running runtime's programs folder and the
// catalogs folder beside it. Each counts only while it and every folder
// above it pass the machine-owners check. Tests replace it.
var runtimeInstallFolders = func() (tools, catalogs string) {
	self, err := os.Executable()
	if err != nil {
		return "", ""
	}
	tools = filepath.Dir(self)
	return tools, filepath.Join(filepath.Dir(tools), "catalogs")
}

// machineOwnersCheck is the machine-owners check of a file or a folder;
// tests replace it with one that names their own account.
var (
	machineOwnedFile   = func(path string) error { return trustedpath.CheckFile(path, trustedpath.MachineOwners()) }
	machineOwnedFolder = func(path string) error { return trustedpath.CheckFolderWithin(path, trustedpath.MachineOwners()) }
)

// errNoVouch is the definite answer for bytes nothing vouches for.
var errNoVouch = errors.Join(oasetup.ErrImageUntrusted, errors.New("applications: neither an installed program of this runtime nor a machine-owned catalog vouches for the image's bytes"))

// bytesVouched reports nil when the bytes with digest and size are those of
// a program in the runtime's machine-owned install, or a machine-owned
// catalog lists digest at or above the highest floor line.
func bytesVouched(ctx context.Context, digest string, size int64) error {
	if digest == "" {
		return errNoVouch
	}
	tools, catalogs := runtimeInstallFolders()
	if installedProgramHas(ctx, tools, digest, size) {
		return nil
	}
	switch err := readUnixPackageCatalogs(ctx, catalogs).Vouch(digest); {
	case err == nil:
		return nil
	case errors.Is(err, oasetup.ErrCatalogUnread):
		// Not known now: the trust check reads again within its caller's time.
		return err
	}
	return errNoVouch
}

// installedProgramHas reports whether a program in tools has digest. Only
// files of the same size are read, each through a held descriptor after the
// machine-owners check.
func installedProgramHas(ctx context.Context, tools, digest string, size int64) bool {
	if tools == "" || size < 1 || machineOwnedFolder(tools) != nil {
		return false
	}
	entries, err := os.ReadDir(tools)
	if err != nil {
		return false
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() != size {
			continue
		}
		path := filepath.Join(tools, e.Name())
		if machineOwnedFile(path) != nil {
			continue
		}
		if got, err := heldFileSHA256(ctx, path, size); err == nil && got == digest {
			return true
		}
	}
	return false
}

// heldFileSHA256 hashes path's bytes through one descriptor opened without
// following links, refusing a file whose size is not size.
func heldFileSHA256(ctx context.Context, path string, size int64) (string, error) {
	held, err := fileid.Open(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return "", err
	}
	defer held.Close()
	sum := sha256.New()
	if n, err := io.Copy(sum, io.NewSectionReader(held.File(), 0, size+1)); err != nil || n != size {
		return "", errors.Join(err, errors.New("applications: the file changed while read"))
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// programBytesVouched is bytesVouched for the image program names, read
// through one held descriptor.
func programBytesVouched(ctx context.Context, program string) error {
	held, err := fileid.Open(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if errors.Is(err, os.ErrNotExist) {
		return errors.Join(oasetup.ErrImageUntrusted, err)
	}
	if err != nil {
		return err
	}
	defer held.Close()
	info, err := held.File().Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > applicationAgentImageLimit {
		return errors.Join(oasetup.ErrImageUntrusted, fmt.Errorf("applications: %s is not a bounded regular file", program))
	}
	sum := sha256.New()
	if n, err := io.Copy(sum, io.NewSectionReader(held.File(), 0, info.Size()+1)); err != nil || n != info.Size() {
		return errors.Join(err, errors.New("applications: the image changed while read"))
	}
	return bytesVouched(ctx, hex.EncodeToString(sum.Sum(nil)), info.Size())
}

// readUnixPackageCatalogs reads catalogs/*.sha256 beside the runtime's
// install. The folder and each catalog pass the machine-owners check, and
// each catalog is read through a held descriptor.
func readUnixPackageCatalogs(ctx context.Context, dir string) oasetup.PackageCatalogs {
	if dir == "" {
		return oasetup.PackageCatalogs{}
	}
	if err := machineOwnedFolder(dir); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("applications: the package catalogs folder is not machine-owned; its catalogs vouch for nothing: %v", err)
		}
		return oasetup.PackageCatalogs{}
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return oasetup.PackageCatalogs{}
	}
	if err != nil {
		log.Printf("applications: the package catalogs could not be listed now: %v", err)
		return oasetup.UnreadCatalogs(err)
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			names = append(names, e.Name())
		}
	}
	return oasetup.ReadCatalogFolder(dir, names, func(path string) ([]byte, error) { return readUnixPackageCatalog(ctx, path) }, log.Printf)
}

func readUnixPackageCatalog(ctx context.Context, path string) ([]byte, error) {
	if err := machineOwnedFile(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, errors.Join(oasetup.ErrCatalogNotMachineOwned, err)
	}
	held, err := fileid.Open(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return nil, err
	}
	defer held.Close()
	return io.ReadAll(io.LimitReader(io.NewSectionReader(held.File(), 0, oasetup.MaxPackageCatalogBytes+1), oasetup.MaxPackageCatalogBytes+1))
}

// packageCatalogFolder is the catalogs folder beside the runtime's tools,
// or "" without one.
func packageCatalogFolder() string {
	_, catalogs := runtimeInstallFolders()
	return catalogs
}
