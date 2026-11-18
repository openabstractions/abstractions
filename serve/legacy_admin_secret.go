package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	asks "github.com/openabstractions/abstraction-asks/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// legacyAdminSecrets are the plaintext admin secrets the standalone asks and
// rights services wrote under the account's configuration folder.
var legacyAdminSecrets = []string{
	filepath.Join("openabstractions", "asks", "admin.secret"),
	filepath.Join("openabstractions", "rights", "admin.secret"),
}

// removeLegacyAdminSecrets deletes each legacy admin secret under configDir
// and logs each one it removed or could not remove. Every other file in those
// folders stays.
func removeLegacyAdminSecrets(configDir string) {
	for _, name := range legacyAdminSecrets {
		removeLegacyAdminSecret(filepath.Join(configDir, name))
	}
}

func removeLegacyAdminSecret(path string) {
	err := os.Remove(path)
	switch {
	case err == nil:
		runtimeDiagnostic(logstore.LevelInfo, "runtime: removed the old plaintext admin secret "+path)
	case !errors.Is(err, fs.ErrNotExist):
		runtimeDiagnostic(logstore.LevelWarn, "runtime: old plaintext admin secret: "+err.Error())
	}
}

// removeAccountLegacyAdminSecrets deletes the admin secret in this account's
// legacy asks and rights state folders, as those services name them.
func removeAccountLegacyAdminSecrets() {
	for _, dir := range []string{asks.DefaultStateDir(), rights.DefaultStateDir()} {
		if dir != "" {
			removeLegacyAdminSecret(filepath.Join(dir, "admin.secret"))
		}
	}
}
