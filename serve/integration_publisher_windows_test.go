//go:build oa_identitytest && windows

package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// publisherRun is an integration run whose images carry the publisher a
// test assigns to their bytes, with an account root beside the machine
// root and file versions read from the version table.
type publisherRun struct {
	*unsignedRun
	machineRoot, accountRoot string
	versions                 map[string]identity.FileVersion
	codes                    map[string]identity.Code
	keys                     map[string]string
	logged                   *bytes.Buffer
}

func newPublisherRun(t *testing.T) *publisherRun {
	t.Helper()
	run, machineRoot := newIntegrationRun(t)
	accountRoot := t.TempDir()
	oasetup.IntegrationAccountRoot = func() string { return accountRoot }
	install := t.TempDir()
	identity.IdentityTestDeveloperMachine(t, true, install, func(string) error { return nil })
	runtimeImage := filepath.Join(install, "oa.exe")
	if err := os.WriteFile(runtimeImage, manifestPE([]byte(`{"runtime":"`+t.Name()+`"}`), false), 0o700); err != nil {
		t.Fatal(err)
	}
	p := &publisherRun{unsignedRun: run, machineRoot: machineRoot, accountRoot: accountRoot,
		versions: map[string]identity.FileVersion{}, codes: map[string]identity.Code{}, keys: map[string]string{}, logged: &bytes.Buffer{}}
	savedName, savedVersion, savedPublisher, savedVerify := oasetup.RuntimeImageName, oasetup.PackageVersion, oasetup.ApplicationImagePublisher, verifyNameImage
	oasetup.RuntimeImageName = func() (string, error) { return runtimeImage, nil }
	oasetup.PackageVersion = func(f *os.File) (identity.FileVersion, bool, error) {
		data, err := os.ReadFile(f.Name())
		if err != nil {
			return identity.FileVersion{}, false, err
		}
		v, ok := p.versions[buildSHA(data)]
		return v, ok, nil
	}
	oasetup.ApplicationImagePublisher = func(f *os.File, _ string) (identity.Code, identity.Proof, string, error) {
		return identity.VerifyHeldFilePublisher(f, nil)
	}
	verifyNameImage = func(_ context.Context, program string) (identity.Code, identity.Proof, error) {
		f, err := os.Open(program)
		if err != nil {
			return identity.Code{}, 0, err
		}
		defer f.Close()
		code, proof, _, err := identity.VerifyHeldFilePublisher(f, nil)
		return code, proof, err
	}
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(p.logged, nil)))
	t.Cleanup(func() {
		oasetup.RuntimeImageName, oasetup.PackageVersion, oasetup.ApplicationImagePublisher, verifyNameImage = savedName, savedVersion, savedPublisher, savedVerify
		slog.SetDefault(saved)
	})
	return p
}

// place writes a ComfyUI image into root's comfyui folder, signed by
// publisher ("" for unsigned) at version, and returns its program.
func (p *publisherRun) place(t *testing.T, root, publisher string, version identity.FileVersion, variant bool) string {
	t.Helper()
	program := filepath.Join(root, "comfyui", "comfyui.exe")
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	writeUnsignedImage(t, program, "ComfyUI "+publisher, variant)
	data, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	digest := buildSHA(data)
	p.versions[digest] = version
	if publisher != "" {
		p.codes[digest] = identity.Code{Trusted: true, Subject: publisher, Organization: publisher, CommonName: publisher, Country: "US", Product: "ComfyUI", OriginalName: "comfyui.exe"}
		p.keys[digest] = "authenticode-dn-sha256:" + strings.Repeat(strings.ToLower(publisher[:1]), 64)
	}
	return program
}

// sign makes the placed images carry their publishers; a test calls it once,
// after placing every image.
func (p *publisherRun) sign(t *testing.T) {
	t.Helper()
	identity.IdentityTestTrust(t, p.codes)
	identity.IdentityTestPublisherKeys(t, p.keys)
}

// hideAccount and showAccount stand for the account copy's install: the
// account root is read only once it is shown.
func (p *publisherRun) hideAccount() { oasetup.IntegrationAccountRoot = func() string { return "" } }
func (p *publisherRun) showAccount() {
	oasetup.IntegrationAccountRoot = func() string { return p.accountRoot }
}

// A newer account copy signed by the machine copy's publisher takes over
// another maker's name from the copy an administrator placed: the
// registration and the name's rules move to it.
func TestNewerAccountCopyTakesOverMachineCopy(t *testing.T) {
	run := newPublisherRun(t)
	var takers []string
	run.d.takeOverName = func(_ context.Context, _ string, to rwire.Subject) (string, error) {
		takers = append(takers, to.Program)
		return "", nil
	}
	machineProgram := run.place(t, run.machineRoot, "Acme", identity.FileVersion{0, 9, 1, 0}, false)
	accountProgram := run.place(t, run.accountRoot, "Acme", identity.FileVersion{0, 9, 2, 0}, true)
	run.sign(t)
	run.hideAccount()
	run.program = machineProgram
	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, machineProgram) {
		t.Fatalf("the machine copy did not register: %v %+v\n%s", ok, f.Source, run.logged)
	}
	run.showAccount()
	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, accountProgram) {
		t.Fatalf("the newer account copy of the same publisher did not take the name: %v %+v\n%s", ok, f.Source, run.logged)
	}
	moved := false
	for _, taker := range takers {
		moved = moved || oasetup.SamePrograms(taker, accountProgram)
	}
	if !moved {
		t.Fatalf("the name's rules did not follow the publisher to the account copy: %v", takers)
	}
}

// Another publisher's image that names an app a publisher holds registers
// nothing, takes none of its rules and writes one log line; the holder's
// registration stays.
func TestAccountNameStaysWithItsPublisher(t *testing.T) {
	run := newPublisherRun(t)
	moved := 0
	run.d.takeOverName = func(context.Context, string, rwire.Subject) (string, error) { moved++; return "", nil }
	machineProgram := run.place(t, run.machineRoot, "Acme", identity.FileVersion{0, 9, 1, 0}, false)
	accountProgram := run.place(t, run.accountRoot, "Other", identity.FileVersion{0, 9, 2, 0}, true)
	run.sign(t)
	run.hideAccount()
	run.program = machineProgram
	run.d.discoverIntegrations(run.ctx)
	if _, _, ok := run.entry(); !ok {
		t.Fatalf("the machine copy did not register:\n%s", run.logged)
	}
	before := moved
	run.showAccount()
	run.logged.Reset()
	if err := run.d.protectedNameAdmits(run.ctx, nil, accountProgram, "comfyui"); err == nil || !strings.Contains(err.Error(), "another publisher") {
		t.Fatalf("another publisher's image was admitted to the name: %v\n%s", err, run.logged)
	}
	if n := strings.Count(run.logged.String(), "a program of another publisher claimed an integration's name"); n != 1 {
		t.Fatalf("want one log line for the other publisher, got %d:\n%s", n, run.logged)
	}
	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, machineProgram) || f.Source.Code.Organization != "Acme" {
		t.Fatalf("the name moved to another publisher: %v %+v", ok, f.Source)
	}
	if moved != before {
		t.Fatalf("the holder's rules moved %d times to another publisher", moved-before)
	}
}

// An unsigned account image of another maker's name is one exact file: it
// takes no rules and no permit from the publisher that holds the name, even
// when a package catalog vouches for its bytes and its version is higher.
// Its registration of the held name is refused; the name stays with the
// machine copy, which the Apps row shows.
func TestUnsignedAccountImageTakesNoHeldName(t *testing.T) {
	run := newPublisherRun(t)
	moved, granted := 0, 0
	run.d.takeOverName = func(context.Context, string, rwire.Subject) (string, error) { moved++; return "", nil }
	run.d.grantUnheldName = func(context.Context, string, rwire.Subject) (bool, error) { granted++; return true, nil }
	machineProgram := run.place(t, run.machineRoot, "Acme", identity.FileVersion{0, 9, 1, 0}, false)
	accountProgram := run.place(t, run.accountRoot, "", identity.FileVersion{0, 9, 2, 0}, true)
	run.sign(t)
	data, err := os.ReadFile(accountProgram)
	if err != nil {
		t.Fatal(err)
	}
	catalogs := filepath.Join(filepath.Dir(runtimeImageMust(t)), "catalogs")
	if err := os.MkdirAll(catalogs, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catalogs, "0.9.1.sha256"), []byte("floor 0.9.0\n"+buildSHA(data)+" comfyui.exe 0.9.2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run.hideAccount()
	run.program = machineProgram
	run.d.discoverIntegrations(run.ctx)
	if _, _, ok := run.entry(); !ok {
		t.Fatalf("the machine copy did not register:\n%s", run.logged)
	}
	before := moved
	run.showAccount()
	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, machineProgram) {
		t.Fatalf("an unsigned account image took a publisher's name: %v %+v\n%s", ok, f.Source, run.logged)
	}
	if err := run.d.protectedNameAdmits(run.ctx, nil, accountProgram, "comfyui"); err == nil {
		t.Fatal("an unsigned account image was admitted to a publisher's name")
	}
	if err := run.d.installedNameForSelf(run.ctx, "comfyui", accountProgram); err != nil {
		t.Fatalf("the unsigned image's own registration: %v", err)
	}
	if moved != before || granted != 0 {
		t.Fatalf("an unsigned account image took rules (%d) or a permit without the person (%d)\n%s", moved-before, granted, run.logged)
	}
}

func runtimeImageMust(t *testing.T) string {
	t.Helper()
	image, err := oasetup.RuntimeImageName()
	if err != nil {
		t.Fatal(err)
	}
	return image
}

// A per-user copy that holds the name keeps it through a pass whose signer
// verdict for it could not be read: neither copy is chosen that pass, a
// recheck is asked for, and the name never moves to the machine copy.
func TestAnUnreadAccountCopyKeepsTheName(t *testing.T) {
	run := newPublisherRun(t)
	var takers []string
	run.d.takeOverName = func(_ context.Context, _ string, to rwire.Subject) (string, error) {
		takers = append(takers, to.Program)
		return "", nil
	}
	machineProgram := run.place(t, run.machineRoot, "Acme", identity.FileVersion{0, 9, 1, 0}, false)
	accountProgram := run.place(t, run.accountRoot, "Acme", identity.FileVersion{0, 9, 2, 0}, true)
	run.sign(t)
	unread := false
	signer := oasetup.ApplicationImagePublisher
	oasetup.ApplicationImagePublisher = func(f *os.File, program string) (identity.Code, identity.Proof, string, error) {
		if unread && oasetup.SamePrograms(program, accountProgram) {
			return identity.Code{Status: identity.StatusRevocationUnknown}, 0, "", nil
		}
		return signer(f, program)
	}
	run.program = accountProgram
	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, accountProgram) {
		t.Fatalf("the newer account copy did not take the name: %v %+v\n%s", ok, f.Source, run.logged)
	}
	unread = true
	takers = nil
	copies, recheck := run.d.chooseIntegrationCopies(run.ctx, oasetup.InstalledIntegrations())
	for _, c := range copies {
		if filepath.Base(c.Folder) == "comfyui" {
			t.Fatalf("a copy was chosen while the account copy's signer was not read: %s\n%s", c.Folder, run.logged)
		}
	}
	if !recheck {
		t.Fatal("no recheck was asked for after an unread signer")
	}
	run.d.discoverIntegrations(run.ctx)
	unread = false
	run.d.discoverIntegrations(run.ctx)
	if _, f, ok := run.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, accountProgram) {
		t.Fatalf("the account copy lost the name: %v %+v\n%s", ok, f.Source, run.logged)
	}
	for _, taker := range takers {
		if oasetup.SamePrograms(taker, machineProgram) {
			t.Fatalf("the name's rules moved to the machine copy: %v\n%s", takers, run.logged)
		}
	}
}

// An enrolled helper of another maker's name whose signer chain could not be
// built reads as not read, never as another publisher: its enrollment is not
// read as none.
func TestAnEnrolledHelperWithAnUnbuiltChainIsNotRead(t *testing.T) {
	run := newPublisherRun(t)
	run.place(t, run.machineRoot, "Acme", identity.FileVersion{0, 9, 1, 0}, false)
	accountProgram := run.place(t, run.accountRoot, "Acme", identity.FileVersion{0, 9, 2, 0}, true)
	run.sign(t)
	image := applicationAgentImage{Program: accountProgram, publisherNotRead: true}
	decided, err := enrolledNameHolderDecides(image, selfMark{Trusted: true, Publisher: "Acme"}, "comfyui")
	if !decided || !errors.Is(err, oasetup.ErrTrustNotRead) || errors.Is(err, errProtectedNameUntrusted) {
		t.Fatalf("an unbuilt chain answered %v %v, want not read", decided, err)
	}
}

// An enrolled helper whose revocation could not be answered, as on a PC
// without internet, holds its name for the recorded publisher and binds
// nothing for another one.
func TestAnEnrolledHelperOfflineHoldsForItsRecordedPublisher(t *testing.T) {
	run := newPublisherRun(t)
	run.place(t, run.machineRoot, "Acme", identity.FileVersion{0, 9, 1, 0}, false)
	accountProgram := run.place(t, run.accountRoot, "Acme", identity.FileVersion{0, 9, 2, 0}, true)
	run.sign(t)
	mark := selfMark{Trusted: true, Publisher: "Acme"}
	offline := applicationAgentImage{Program: accountProgram, publisherNotRead: true, revocationNotRead: true, unreadSubject: "Acme"}
	if decided, err := enrolledNameHolderDecides(offline, mark, "comfyui"); !decided || err != nil {
		t.Fatalf("the recorded publisher offline answered %v %v, want held", decided, err)
	}
	offline.unreadSubject = "Other"
	if decided, err := enrolledNameHolderDecides(offline, mark, "comfyui"); !decided || !errors.Is(err, errNameOtherPublisher) {
		t.Fatalf("another publisher offline answered %v %v, want refused", decided, err)
	}
}
