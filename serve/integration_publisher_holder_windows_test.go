//go:build oa_identitytest && windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"

	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// publisherSubjectOf is the publisher subject of a test image signed by
// publisher through publisherRun.place.
func publisherSubjectOf(t *testing.T, publisher string) string {
	t.Helper()
	p, ok := identity.PublisherOfCode(identity.Code{Trusted: true, Subject: publisher, Organization: publisher, CommonName: publisher, Country: "US", Product: "ComfyUI", OriginalName: "comfyui.exe"}, identity.ProofBound)
	if !ok {
		t.Fatal("no publisher")
	}
	s, ok := p.Subject()
	if !ok {
		t.Fatal("no publisher subject")
	}
	return s
}

// An account copy of another maker's name takes the name's rules only from
// a holder of its own trusted publisher. A holder of another publisher whose
// registration left with its folder, and an unsigned holder, keep their
// rules, and no permit is written without the person; a holder not read
// waits for the next pass.
func TestAccountCopyTakesRulesOnlyFromItsPublisher(t *testing.T) {
	for _, tc := range []struct {
		name   string
		holder func(t *testing.T, run *publisherRun) string
		err    error
		moves  bool
	}{
		{"same publisher", func(t *testing.T, _ *publisherRun) string { return publisherSubjectOf(t, "Acme") }, nil, true},
		{"another publisher after its folder left", func(t *testing.T, _ *publisherRun) string { return publisherSubjectOf(t, "Acme") }, nil, false},
		{"unsigned holder", func(t *testing.T, run *publisherRun) string {
			program := filepath.Join(t.TempDir(), "comfyui.exe")
			writeUnsignedImage(t, program, "kept unsigned ComfyUI", false)
			return program
		}, nil, false},
		{"holder gone", func(t *testing.T, run *publisherRun) string { return filepath.Join(t.TempDir(), "gone", "comfyui.exe") }, nil, false},
		{"holder not read", func(*testing.T, *publisherRun) string { return "" }, errors.New("rights store busy"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := newPublisherRun(t)
			moved, granted := 0, 0
			run.d.takeOverName = func(context.Context, string, rwire.Subject) (string, error) { moved++; return "", nil }
			run.d.grantUnheldName = func(context.Context, string, rwire.Subject) (bool, error) { granted++; return true, nil }
			signer := "Acme"
			if tc.name == "another publisher after its folder left" {
				signer = "Other"
			}
			accountProgram := run.place(t, run.accountRoot, signer, identity.FileVersion{0, 9, 2, 0}, false)
			run.sign(t)
			holder := tc.holder(t, run)
			run.d.nameHolder = func(context.Context, string, string) (rwire.Subject, bool, error) {
				return rwire.Subject{Account: run.d.owner, Program: holder}, tc.err == nil, tc.err
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(accountProgram), "connect.json"), []byte(`{"format":3,"program":`+jsonString(accountProgram)+`,"install":"0123456789abcdef0123456789abcdef"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			run.program = accountProgram
			run.d.discoverIntegrations(run.ctx)
			if got := moved > 0; got != tc.moves {
				t.Fatalf("rules moved %d times, want moves=%v\n%s", moved, tc.moves, run.logged)
			}
			if !tc.moves && granted != 0 {
				t.Fatalf("a permit was written without the person %d times\n%s", granted, run.logged)
			}
		})
	}
}

// A trusted signature that names no publisher counts as no signature: an
// account image carrying one is one exact file. Without a package catalog
// it is not registered, and it takes no rules and no permit.
func TestNamelessSignatureIsOneExactFile(t *testing.T) {
	run := newPublisherRun(t)
	moved, granted := 0, 0
	run.d.takeOverName = func(context.Context, string, rwire.Subject) (string, error) { moved++; return "", nil }
	run.d.grantUnheldName = func(context.Context, string, rwire.Subject) (bool, error) { granted++; return true, nil }
	accountProgram := run.place(t, run.accountRoot, "Nameless", identity.FileVersion{0, 9, 2, 0}, false)
	data, err := os.ReadFile(accountProgram)
	if err != nil {
		t.Fatal(err)
	}
	run.codes[buildSHA(data)] = identity.Code{Trusted: true, Status: "valid"}
	run.sign(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(accountProgram), "connect.json"), []byte(`{"format":3,"program":`+jsonString(accountProgram)+`,"install":"0123456789abcdef0123456789abcdef"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run.program = accountProgram
	run.d.discoverIntegrations(run.ctx)
	if moved != 0 || granted != 0 {
		t.Fatalf("a signature without a publisher took rules (%d) or a permit (%d)\n%s", moved, granted, run.logged)
	}
	if _, _, ok := run.entry(); ok {
		t.Fatalf("an account image without a publisher or a catalog registered\n%s", run.logged)
	}
}

// A new install record in the person's own folder keeps a turned-off app
// off, for the same program and for another one.
func TestAccountRecordKeepsTurnOff(t *testing.T) {
	for _, tc := range []struct {
		name    string
		newFile bool
	}{{"same program", false}, {"another program", true}} {
		t.Run(tc.name, func(t *testing.T) {
			run := newPublisherRun(t)
			run.d.takeOverName = run.f.a.rights.takeOverName
			run.d.grantUnheldName = func(context.Context, string, rwire.Subject) (bool, error) { return true, nil }
			run.d.nameHolder = run.f.a.rights.nameHolder
			program := run.place(t, run.accountRoot, "Acme", identity.FileVersion{0, 9, 2, 0}, false)
			run.place(t, t.TempDir(), "Acme", identity.FileVersion{0, 9, 2, 0}, true)
			run.sign(t)
			folder := filepath.Dir(program)
			writeInstallRecord(t, folder, oasetup.IntegrationInstall{Format: 3, Program: program, Install: "0123456789abcdef0123456789abcdef"})
			run.program = program
			run.d.discoverIntegrations(run.ctx)
			entry, _, ok := run.entry()
			if !ok {
				t.Fatalf("the account copy is not registered\n%s", run.logged)
			}
			run.d.operator = func(p string) bool { return oasetup.SamePrograms(p, run.f.panel.Program) }
			off := run.d.removeForPerson(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: entry.Revision}, func() error { return nil })
			if off.Outcome != applications.OutcomeApplied {
				t.Fatalf("Turn off: %+v", off)
			}
			if tc.newFile {
				if err := os.Remove(program); err != nil {
					t.Fatal(err)
				}
				writeUnsignedImage(t, program, "ComfyUI Acme", true)
			}
			writeInstallRecord(t, folder, oasetup.IntegrationInstall{Format: 3, Program: program, Install: "fedcba9876543210fedcba9876543210"})
			run.d.discoverIntegrations(run.ctx)
			if _, _, on := run.entry(); on {
				t.Fatalf("a new record in the person's folder turned the app on\n%s", run.logged)
			}
		})
	}
}

// A program signed by a trusted maker whose image carries no ProductName or
// OriginalFilename stays signed: its registration keeps its signed source,
// with no image pin, and stands again at the next pass.
func TestSignedProgramWithoutProductStaysSigned(t *testing.T) {
	run := newPublisherRun(t)
	program := run.place(t, run.machineRoot, "Acme", identity.FileVersion{0, 9, 1, 0}, false)
	data, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	run.codes[buildSHA(data)] = identity.Code{Trusted: true, Status: "valid", Subject: "Acme", Organization: "Acme", CommonName: "Acme", Country: "US"}
	run.sign(t)
	run.program = program
	for pass := 1; pass <= 2; pass++ {
		run.d.discoverIntegrations(run.ctx)
		_, f, ok := run.entry()
		if !ok || !f.Source.signed() || f.Image != "" {
			t.Fatalf("pass %d: a signed program without product fields lost its signed source: %v %+v\n%s", pass, ok, f.Source, run.logged)
		}
	}
}

// A verdict Windows could not finish, an unchecked revocation or an unbuilt
// chain, is a publisher not read: the claim waits and nothing is unenrolled.
func TestUnfinishedVerdictIsNotRead(t *testing.T) {
	holder := oasetup.PublisherHolder{Program: `C:\holder.exe`, Maker: identity.Maker{CommonName: "Acme"}, Signed: true}
	for _, status := range []string{identity.StatusRevocationUnknown, "signed, but the certificate chain could not be built"} {
		held := &oasetup.HeldApplicationManifest{Code: identity.Code{Status: status}, Proof: identity.ProofInvalid}
		if err := holderDecides(context.Background(), `C:\claim.exe`, "comfyui", held, holder); !errors.Is(err, oasetup.ErrTrustNotRead) {
			t.Fatalf("%s: %v, want a verdict not read", status, err)
		}
	}
	held := &oasetup.HeldApplicationManifest{Code: identity.Code{Status: "signed by a revoked certificate"}, Proof: identity.ProofInvalid}
	if err := holderDecides(context.Background(), `C:\claim.exe`, "comfyui", held, holder); !errors.Is(err, errProtectedNameUntrusted) {
		t.Fatalf("a revoked signature: %v, want refused", err)
	}
}
