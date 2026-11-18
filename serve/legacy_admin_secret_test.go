package main

import (
	"os"
	"path/filepath"
	"testing"
)

// An update removes the plaintext admin secrets the standalone asks and
// rights services left, and keeps every other file beside them.
func TestRuntimeStartRemovesLegacyAdminSecrets(t *testing.T) {
	config := t.TempDir()
	for _, service := range []string{"asks", "rights"} {
		dir := filepath.Join(config, "openabstractions", service)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"admin.secret", "kept.json"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	removeLegacyAdminSecrets(config)
	removeLegacyAdminSecrets(config)
	for _, service := range []string{"asks", "rights"} {
		dir := filepath.Join(config, "openabstractions", service)
		if _, err := os.Stat(filepath.Join(dir, "admin.secret")); !os.IsNotExist(err) {
			t.Fatalf("%s admin.secret remains: %v", service, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "kept.json")); err != nil {
			t.Fatalf("%s kept.json removed: %v", service, err)
		}
	}
}
