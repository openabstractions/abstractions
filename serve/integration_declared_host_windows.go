package main

import (
	"context"
	"path/filepath"

	"github.com/openabstractions/abstraction-storage/go/layout"
)

// declaredHostPath resolves a declared host path under this account's local
// application data.
func declaredHostPath(declared string) (string, bool) {
	local, _, err := layout.WindowsAccountFolders(layout.Current())
	if err != nil || !filepath.IsAbs(local) {
		return "", false
	}
	return filepath.Join(local, filepath.FromSlash(declared)), true
}

// declaredHostFile holds host once: it reports the file and its identity
// when its image carries a valid signature of signer, the publisher key the
// declaration names.
func declaredHostFile(ctx context.Context, host, signer string) (program, key string, ok bool) {
	held, source, err := holdDeclaredVendor(ctx, host, signer)
	if err != nil {
		return "", "", false
	}
	if held.Close() != nil || source.FileKey == "" {
		return "", "", false
	}
	return source.Program, source.FileKey, true
}
