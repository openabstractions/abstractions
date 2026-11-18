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

// declaredHostFile holds host once: it reports the file, its identity and
// its title when its image carries a valid signature of signer, the
// publisher key the declaration names. The title is the program's own
// description from that signed image, else the signer's name.
func declaredHostFile(ctx context.Context, host, signer string) (program, key, title string, ok bool) {
	held, source, err := holdDeclaredVendor(ctx, host, signer)
	if err != nil {
		return "", "", "", false
	}
	if held.Close() != nil || source.FileKey == "" {
		return "", "", "", false
	}
	title = source.Code.Description
	if title == "" {
		title = source.Code.Subject
	}
	return source.Program, source.FileKey, title, true
}
