//go:build windows

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
)

// signedRemovalFile is a registration of name from a real program at
// program, with the signature this computer verifies on it.
func signedRemovalFile(t *testing.T, name, program, title string) (wire.ApplicationDescriptor, applicationV3ManifestFile) {
	t.Helper()
	code, proof, err := identity.VerifyFile(program, nil)
	if err != nil {
		t.Fatal(err)
	}
	v := wire.ApplicationDescriptor{Name: name, Program: program, Title: title}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	f := applicationV3ManifestFile{Raw: raw, Digest: applicationV3Hash(raw),
		Source: applicationV3Source{Program: program, FileKey: applicationV3Hash([]byte(program)), Code: code, Proof: proof}}
	if !identity.IsPublisherSubject(removalAddress(f)) {
		t.Fatalf("%s reads no publisher subject: %+v", program, code)
	}
	return v, f
}

// The person removes an app whose program its publisher signs. The same
// signed program in another folder, registering itself under a new name,
// matches by its publisher subject and reads forbidden reason removed; a
// program of no publisher registers.
func TestRemovedSignedProgramIsRefusedFromAnotherFolder(t *testing.T) {
	run := newRemovalRun(t)
	// Git for Windows, which every build of this repository uses, carries
	// Git Credential Manager with its publisher's embedded signature; a copy
	// in another folder is the same program at another path.
	first := filepath.Join(os.Getenv("ProgramFiles"), "Git", "mingw64", "bin", "git-credential-manager.exe")
	second := signedCopy(t, first)
	v, f := signedRemovalFile(t, "signed-app", first, "Signed App")
	if out := run.d.publishApplicationV3(t.Context(), v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("first register: %+v", out)
	}
	removed := run.d.removeForPerson(t.Context(), run.panel,
		applications.ChangeRequest{Application: "signed-app", ExpectedRevision: run.d.v3.entries["signed-app"].Revision}, func() error { return nil })
	if removed.Outcome != applications.OutcomeApplied {
		t.Fatalf("remove for person: %+v", removed)
	}
	firstPublisher := removalAddress(f)
	v, f = signedRemovalFile(t, "signed-other", second, "Signed Other")
	if removalAddress(f) != firstPublisher {
		t.Fatal("the two programs read different publishers")
	}
	if out := run.d.publishApplicationV3(t.Context(), v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "removed" {
		t.Fatalf("the signed program from another folder after the Remove: %+v", out)
	}
	if out := run.register("unsigned-app", "Unsigned App"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("a program of no publisher: %+v", out)
	}
}

// signedCopy is a copy of program in a test folder.
func signedCopy(t *testing.T, program string) string {
	t.Helper()
	raw, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), filepath.Base(program))
	if err := os.WriteFile(copied, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	return copied
}
