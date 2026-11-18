package main

import (
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
)

// packageCatalogFolder is catalogs in OA's install folder, or "" without
// an install folder.
func packageCatalogFolder() string {
	install := identity.InstallFolder()
	if install == "" {
		return ""
	}
	return filepath.Join(install, "catalogs")
}
