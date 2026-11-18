//go:build linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// dev trust --publisher on Linux makes an ECDSA key (0600) and a
// code-signing certificate in the account's dev-signing folder (0700),
// hands the entry to the elevated write step and prints the openssl line;
// the entry is the certificate.
func TestLinuxDevTrustMakesKeyAndEntry(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	list := filepath.Join(t.TempDir(), "dev-trust")
	savedFolder, savedCheck, savedElevate := devTrustFolder, devTrustFolderCheck, devElevate
	t.Cleanup(func() { devTrustFolder, devTrustFolderCheck, devElevate = savedFolder, savedCheck, savedElevate })
	devTrustFolder = func() string { return list }
	devTrustFolderCheck = func(string) error { return nil }
	devElevate = func(args []string) error {
		var out, errs bytes.Buffer
		if code := devCommand(args[1:], &out, &errs); code != devExitDone {
			t.Fatalf("elevated %v: %s", args, errs.String())
		}
		return nil
	}
	var out, errs bytes.Buffer
	if code := devCommand([]string{"trust", "--publisher", "acme"}, &out, &errs); code != devExitDone {
		t.Fatalf("dev trust: %d %s", code, errs.String())
	}
	if !strings.Contains(out.String(), "sign with: openssl cms -sign -binary -md sha256 -outform DER -in <file>") {
		t.Fatalf("output %q", out.String())
	}
	entries, _ := filepath.Glob(filepath.Join(list, "*.json"))
	if len(entries) != 1 {
		t.Fatalf("entries %v", entries)
	}
	raw, _ := os.ReadFile(entries[0])
	key, err := identity.DecodeDevTrustEntry(filepath.Base(entries[0]), raw)
	if err != nil || key.Publisher != "acme" || key.Platform != "linux" {
		t.Fatalf("entry %+v %v", key, err)
	}
	store := devStore().(linuxDevStore)
	for path, mode := range map[string]os.FileMode{store.folder: 0o700, store.keyPath(key.PublicKey): 0o600} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s: %v %v, want %v", path, info, err, mode)
		}
	}
}
