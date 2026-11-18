package main

import (
	"errors"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// An update from an unsigned preview in the per-machine installation to
// the signed release's packages keeps the maker: the image record's own
// path lies in the protected install folder, the package's program carries
// the runtime's signer and its tree passes the administrator-only check.
// A recorded path outside that folder, another signer and a tree others
// can change each read as another maker.
func TestUnsignedPreviewInProgramFilesIsTheReleasesMaker(t *testing.T) {
	tools := t.TempDir()
	program := filepath.Join(tools, "engines", "llamacpp", "llamacpp-provider.exe")
	savedFolders, savedSigner, savedCheck := standingInstallFolders, standingSameSigner, integrationMachineCheck
	t.Cleanup(func() { standingInstallFolders, standingSameSigner, integrationMachineCheck = savedFolders, savedSigner, savedCheck })
	for _, c := range []struct {
		name     string
		recorded string
		signer   bool
		machine  bool
		same     bool
	}{
		{"preview in the protected folder", filepath.Join(tools, "modelhostd.exe"), true, true, true},
		{"recorded path outside it", filepath.Join(t.TempDir(), "modelhostd.exe"), true, true, false},
		{"another signer", filepath.Join(tools, "modelhostd.exe"), false, true, false},
		{"a tree others can change", filepath.Join(tools, "modelhostd.exe"), true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			standingInstallFolders = func() []string { return []string{tools} }
			standingSameSigner = func(p string) bool { return c.signer && identity.SamePathName(p, program) }
			integrationMachineCheck = func(string) error {
				if c.machine {
					return nil
				}
				return errors.New("others can change it")
			}
			recorded := applicationV3Source{Program: c.recorded, Proof: identity.ProofUnsigned}
			tk := takeover{image: applicationV3Source{Program: program, Proof: identity.ProofBound}}
			tk.file.Declaration.Program = program
			if got := takeoverMaker(recorded, tk) == ""; got != c.same {
				t.Fatalf("same maker = %v, want %v (%q)", got, c.same, takeoverMaker(recorded, tk))
			}
		})
	}
}
