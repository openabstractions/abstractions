package oasetup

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

// ReadPackageCatalogs reads catalogs\*.sha256 in OA's install folder. Each
// catalog is held and must pass the install-folder check, which reads
// containment and machine ownership through the handle.
func ReadPackageCatalogs(ctx context.Context) PackageCatalogs {
	install := identity.InstallFolder()
	if install == "" {
		return PackageCatalogs{}
	}
	dir := filepath.Join(install, "catalogs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("applications: the package catalogs could not be listed now: %v", err)
			return UnreadCatalogs(err)
		}
		return PackageCatalogs{}
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			names = append(names, e.Name())
		}
	}
	return ReadCatalogFolder(dir, names, func(path string) ([]byte, error) { return ReadPackageCatalog(ctx, path) }, log.Printf)
}

func ReadPackageCatalog(ctx context.Context, path string) ([]byte, error) {
	held, err := fileid.Open(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return nil, err
	}
	defer held.Close()
	file := held.File()
	if err := identity.InstallFolderImage(windows.Handle(file.Fd())); err != nil {
		return nil, errors.Join(ErrCatalogNotMachineOwned, err)
	}
	return io.ReadAll(io.LimitReader(io.NewSectionReader(file, 0, MaxPackageCatalogBytes+1), MaxPackageCatalogBytes+1))
}
