package main

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// readPackageCatalogs reads catalogs\*.sha256 in OA's install folder. Each
// catalog is held and must pass the install-folder check, which reads
// containment and machine ownership through the handle.
func readPackageCatalogs(ctx context.Context) packageCatalogs {
	install := identity.InstallFolder()
	if install == "" {
		return packageCatalogs{}
	}
	dir := filepath.Join(install, "catalogs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("applications: the package catalogs could not be listed now: %v", err)
			return unreadCatalogs(err)
		}
		return packageCatalogs{}
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			names = append(names, e.Name())
		}
	}
	return readCatalogFolder(dir, names, func(path string) ([]byte, error) { return readPackageCatalog(ctx, path) }, log.Printf)
}

func readPackageCatalog(ctx context.Context, path string) ([]byte, error) {
	held, err := fileid.Open(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return nil, err
	}
	defer held.Close()
	file := held.File()
	if err := identity.InstallFolderImage(windows.Handle(file.Fd())); err != nil {
		return nil, errors.Join(errCatalogNotMachineOwned, err)
	}
	return io.ReadAll(io.LimitReader(io.NewSectionReader(file, 0, maxPackageCatalogBytes+1), maxPackageCatalogBytes+1))
}

// packageCatalogFolder is catalogs in OA's install folder, or "" without
// an install folder.
func packageCatalogFolder() string {
	install := identity.InstallFolder()
	if install == "" {
		return ""
	}
	return filepath.Join(install, "catalogs")
}
