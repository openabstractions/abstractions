//go:build windows

package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	identity "github.com/openabstractions/abstraction-identity"
)

// TestAccountPackageFromEngineInstallServesChat installs a local package
// file with `engine install` into the account's engine folder: a test build
// of llamacpp-provider pinned to a stand-in llama-server, with a line that
// names no runtime program. The runtime is a per-machine installation whose
// tools folder only an administrator writes; the account root stands by its
// own folder, a signed program. The provider registers, learns the runtime's
// program from the runtime, starts its engine and answers one chat turn.
func TestAccountPackageFromEngineInstallServesChat(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	staging := t.TempDir()
	noRuntime := func(_, model, config, state string) []string {
		return []string{"--model", model, "--config", config, "--state", state, "--idle", "10m"}
	}
	staged := stageLlamaPackage(t, staging, noRuntime)

	// The package file: the staged root with a manifest the test catalogue
	// pins under its own name.
	const name = "llama.cpp-standin"
	raw, err := os.ReadFile(filepath.Join(staged.root, enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	m, err := engine.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	m.Name, m.Version = name, "1"
	manifest := engine.Encode(m)
	if err := os.WriteFile(filepath.Join(staged.root, enginePackageManifest), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), name+"-1-windows-x64.zip")
	out, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(out)
	entries, err := os.ReadDir(staged.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(staged.root, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		f, err := w.Create(e.Name())
		if err == nil {
			_, err = f.Write(data)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	zipped, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	var entry engineCatalogEntry
	entry.Name, entry.Version, entry.Publisher, entry.ManifestSHA256 = name, "1", "OpenAbstractions", sum(manifest)
	entry.Archive.Name, entry.Archive.Size, entry.Archive.SHA256 = filepath.Base(archive), int64(len(zipped)), sum(zipped)

	tools, _ := newInstallationDir(t)
	withCatalogEntries(t, entry)
	var output, diagnostics bytes.Buffer
	if err := engineInstall([]string{name, "--archive", archive, "--json"}, &output, &diagnostics); err != nil {
		t.Fatalf("engine install: %v\n%s", err, diagnostics.String())
	}
	var answer installedPackageAnswer
	if err := json.Unmarshal(output.Bytes(), &answer); err != nil {
		t.Fatalf("answer %q: %v", output.String(), err)
	}
	program := identity.CanonicalProgramPath(filepath.Join(answer.Folder, filepath.Base(staged.program)))

	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	standingInstallFolders = func() []string { return []string{tools} }
	standingUserInstallFolder = func() string { return "" }
	// A valid signature is the account folder's check; the owner's ACL is
	// the protected folder's and answers no for the account root.
	standingPackageImage = func(candidate string, protected bool) bool {
		return !protected && identity.SamePathName(candidate, program)
	}
	signedByRuntimeSigner(t, program)
	imageIsOurs(t, true)
	servePackageTurn(t, tools, llamaPackage{root: answer.Folder, program: program, model: staged.model})
}
