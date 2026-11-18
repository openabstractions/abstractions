//go:build oa_identitytest && linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509/pkix"
	"encoding/hex"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// linuxUserHome makes a disposable home folder under the person's real home,
// on a file system with persistent file identities, points HOME at it, and
// makes discovery read the production per-user integrations folder.
func linuxUserHome(t *testing.T) string {
	t.Helper()
	real, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.MkdirTemp(real, "oa-home-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	account := oasetup.IntegrationAccountRoot
	oasetup.IntegrationAccountRoot = product.UserIntegrationsFolder
	t.Cleanup(func() { oasetup.IntegrationAccountRoot = account })
	return home
}

// placeLinuxUserIntegration writes a helper named name into the per-user
// integrations folder with its application manifest, each signed by signer
// when signer is not nil, and is the helper's path.
func placeLinuxUserIntegration(t *testing.T, name string, manifest []byte, signer *identity.IdentityTestSigner) string {
	t.Helper()
	folder := filepath.Join(os.Getenv("HOME"), ".local", "lib", "openabstractions", "integrations", name)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(folder, name)
	image, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	image = append(image, t.Name()...)
	if err := os.WriteFile(program, image, 0o755); err != nil {
		t.Fatal(err)
	}
	if signer != nil {
		oasetup.WriteBeside(t, program, identity.DetachedSignatureSuffix, signer.Sign(t, image))
	}
	oasetup.WriteSignedBeside(t, program, oasetup.ApplicationManifestBeside, manifest, signer)
	return program
}

// TestLinuxUserIntegrationFolderRegistersSignedHelper: a signed helper in
// ~/.local/lib/openabstractions/integrations/<helper>/ registers as the app
// its folder names, through the production discovery pass and folder.
func TestLinuxUserIntegrationFolderRegistersSignedHelper(t *testing.T) {
	signer := oasetup.ListedLinuxSigner(t)
	linuxUserHome(t)
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedLinuxDecoder); err != nil {
		t.Fatal(err)
	}
	app, _ := linuxPanelDocuments()
	program := placeLinuxUserIntegration(t, linuxPanelApp, app, &signer)
	run.d.discoverIntegrations(run.ctx)
	run.d.mu.Lock()
	f, ok := run.d.v3.files[linuxPanelApp]
	run.d.mu.Unlock()
	if !ok || !oasetup.SamePrograms(f.Source.Program, program) {
		t.Fatalf("the per-user helper %s is not registered: %v %+v", program, ok, f.Source)
	}
}

// sourceFile reads a file of this checkout by its path from the checkout's
// root, through the source path this test program was built from.
func sourceFile(t *testing.T, parts ...string) []byte {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(append([]string{filepath.Dir(filepath.Dir(here))}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestLinuxPreviewCopyNameMovesToPackage: a preview's per-account copy of
// the Claude helper holds the app's name through its legacy entry. The
// package installed in the per-user folder, signed by the runtime's own
// certificate, takes the name over in one discovery pass, and the legacy
// entry goes.
func TestLinuxPreviewCopyNameMovesToPackage(t *testing.T) {
	const helper = "oa-claude-integration"
	signer := oasetup.ListedLinuxSigner(t)
	oasetup.AsRuntime(t, oasetup.LinuxSignedProgram(t, &signer))
	linuxUserHome(t)
	run := newSelfRegisteredRun(t)
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{ApplicationLogs: true})
	if err != nil {
		t.Fatal(err)
	}
	run.f.a.rights.policy.Definitions = catalog
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	run.d.takeOverName = run.f.a.rights.takeOverName
	run.d.chatCarry = func(context.Context, string, string, string) error { return nil }
	config, err := layout.SetupConfig()
	if err != nil {
		t.Fatal(err)
	}
	preview := filepath.Join(config, "agent-integrations", helper)
	if err := os.MkdirAll(filepath.Dir(preview), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(preview, []byte("a preview's copy"), 0o700); err != nil {
		t.Fatal(err)
	}
	agent1478Register(t, run, helper, preview)
	// From here the production trust check answers: the runtime's own
	// certificate.
	run.d.imageTrust = nil

	program := placeLinuxUserIntegration(t, helper, sourceFile(t, "adopters", "claude", "manifest", "application-manifest.json"), &signer)
	oasetup.WriteSignedBeside(t, program, oasetup.PanelManifestBeside, sourceFile(t, "adopters", "claude", "manifest", "panel-manifest.json"), &signer)
	run.d.discoverIntegrations(run.ctx)

	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	if f, ok := run.d.v3.files[helper]; !ok || !oasetup.SamePrograms(f.Source.Program, program) {
		t.Fatalf("the package's helper does not hold the name: %v %+v", ok, f.Source)
	}
	if legacy, ok := run.d.descriptors[helper]; ok && oasetup.SamePrograms(legacy.Program, preview) {
		t.Fatalf("the preview copy's legacy entry stays: %+v", legacy)
	}
}

// TestLinuxUnsignedPackageRegistersNothing: an unsigned package in the
// per-user folder registers nothing under its name, with one log line, and
// asks no question.
func TestLinuxUnsignedPackageRegistersNothing(t *testing.T) {
	linuxUserHome(t)
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedLinuxDecoder); err != nil {
		t.Fatal(err)
	}
	app, panel := linuxPanelDocuments()
	program := placeLinuxUserIntegration(t, linuxPanelApp, app, nil)
	oasetup.WriteSignedBeside(t, program, oasetup.PanelManifestBeside, panel, nil)
	var logs bytes.Buffer
	slogTo(t, &logs)
	run.d.discoverIntegrations(run.ctx)
	run.d.mu.Lock()
	_, registered := run.d.v3.files[linuxPanelApp]
	_, waiting := run.d.unconfirmed[linuxPanelApp]
	run.d.mu.Unlock()
	if registered || waiting {
		t.Fatalf("the unsigned package registered %v, asks %v", registered, waiting)
	}
	if n := strings.Count(logs.String(), "unsigned integration in the account folder not registered"); n != 1 {
		t.Fatalf("log lines naming the unsigned package: %d\n%s", n, logs.String())
	}
}

// slogTo sends the default structured log to w for the rest of the test.
func slogTo(t *testing.T, w io.Writer) {
	t.Helper()
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.MultiWriter(w, os.Stderr), nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })
}

// TestLinuxUserIntegrationUpdateWakesFirstTime: an update exchanges a
// registered per-user helper for a new signed image. The start of the next
// wake registers the new image before it begins, so the first wake after the
// update starts the new version.
func TestLinuxUserIntegrationUpdateWakesFirstTime(t *testing.T) {
	signer := oasetup.ListedLinuxSigner(t)
	u := connectedLinuxUserIntegration(t, &signer)
	before := u.registered()
	u.update(t, &signer, false)
	u.run.d.followIntegrationBeforeStart(u.run.ctx, linuxPanelApp)
	after := u.registered()
	if !oasetup.SamePrograms(after.Source.Program, u.program) || after.Source.FileKey == before.Source.FileKey {
		t.Fatalf("the start did not register the updated helper: before %+v, after %+v", before.Source, after.Source)
	}
	if !u.connected() {
		t.Fatal("the signed update lost its connection: Rights did not accept it as the same app")
	}
	if pin := u.rights.policy.PinOf(u.run.ctx, u.subject); pin.Digest != u.updated {
		t.Fatalf("the image pin stayed at %q, want the update %q", pin.Digest, u.updated)
	}
	u.permissionsKept(t)
}

// TestLinuxUserIntegrationUpdateThatIsNotTheSameAppAsks: a connected
// per-user helper replaced by an image another certificate signed, or by an
// unsigned one, is not accepted as the same app; one whose signature cannot
// be read moves no pin and connects once its signature reads. The person's
// permissions stay.
func TestLinuxUserIntegrationUpdateThatIsNotTheSameAppAsks(t *testing.T) {
	for _, c := range []struct {
		name       string
		signer     func(t *testing.T) *identity.IdentityTestSigner
		unreadable bool
	}{
		{"another signer", func(t *testing.T) *identity.IdentityTestSigner {
			other := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OA Test Stranger"}, nil, false)
			return &other
		}, false},
		{"unsigned", func(*testing.T) *identity.IdentityTestSigner { return nil }, false},
		{"unreadable signature", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.unreadable && os.Geteuid() == 0 {
				t.Skip("root reads a file whatever its mode")
			}
			signer := oasetup.ListedLinuxSigner(t)
			u := connectedLinuxUserIntegration(t, &signer)
			pinned := u.rights.policy.PinOf(u.run.ctx, u.subject).Digest
			by := &signer
			if c.signer != nil {
				by = c.signer(t)
			}
			u.update(t, by, c.unreadable)
			u.run.d.followIntegrationBeforeStart(u.run.ctx, linuxPanelApp)
			if pin := u.rights.policy.PinOf(u.run.ctx, u.subject); pin.Digest != pinned {
				t.Fatalf("the image pin moved from %q to %q", pinned, pin.Digest)
			}
			if c.unreadable {
				// Once the signature reads, the same records give the
				// connection back.
				if err := os.Chmod(u.program+identity.DetachedSignatureSuffix, 0o600); err != nil {
					t.Fatal(err)
				}
				u.run.d.followIntegrationBeforeStart(u.run.ctx, linuxPanelApp)
				if !u.connected() {
					t.Fatal("an update whose signature could not be read ended the connection")
				}
			} else if u.connected() {
				t.Fatal("an image that is not the same app kept the connection with no question")
			}
			u.permissionsKept(t)
		})
	}
}

// linuxUserIntegration is a per-user helper connected by its install, with
// the Connect rule a signed app's Connect writes and the image it pins.
type linuxUserIntegration struct {
	run              *selfRegisteredRun
	rights           *runtimeRights
	program, updated string
	subject          rwire.Subject
	rule             rwire.PolicyRule
}

func connectedLinuxUserIntegration(t *testing.T, signer *identity.IdentityTestSigner) *linuxUserIntegration {
	t.Helper()
	linuxUserHome(t)
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedLinuxDecoder); err != nil {
		t.Fatal(err)
	}
	r := run.f.a.rights
	run.d.connectRules = r
	run.d.agentExcluded = func(context.Context, string, string) (bool, error) { return false, nil }
	app, panel := linuxPanelDocuments()
	program := placeLinuxUserIntegration(t, linuxPanelApp, app, signer)
	oasetup.WriteSignedBeside(t, program, oasetup.PanelManifestBeside, panel, signer)
	record := `{"format":3,"program":"` + program + `","install":"0123456789abcdef0123456789abcdef"}`
	if err := os.WriteFile(filepath.Join(filepath.Dir(program), "connect.json"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	run.d.discoverIntegrations(run.ctx)
	u := &linuxUserIntegration{run: run, rights: r, program: program,
		subject: rwire.Subject{Account: run.f.answerer.Account, Program: identity.NormalizeSubjectProgram(program)}}
	if !u.connected() {
		t.Fatal("the signed per-user install did not connect")
	}
	const action = "abstraction.test/connected"
	if err := r.policy.RegisterAction(action); err != nil {
		t.Fatal(err)
	}
	u.rule = rwire.PolicyRule{Subject: u.subject, Action: action, Resource: "account", Permit: true}
	f, err := os.Open(program)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	code, proof, err := identity.VerifyHeldFile(f, nil)
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(image)
	connect := rights.ConnectProgram{Path: program, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(image)), Code: code, Proof: proof}
	if _, err := r.policy.WriteConnectRules(run.ctx, linuxPanelApp, strings.Repeat("ab", 24), []rwire.PolicyRule{u.rule}, []rights.ConnectProgram{connect}, r.self(), false, run.ctx.Err, nil); err != nil {
		t.Fatal(err)
	}
	if pin := r.policy.PinOf(run.ctx, u.subject); pin.Digest != connect.SHA256 {
		t.Fatalf("the Connect pinned %q, want %q", pin.Digest, connect.SHA256)
	}
	return u
}

func (u *linuxUserIntegration) registered() applicationV3ManifestFile {
	u.run.d.mu.Lock()
	defer u.run.d.mu.Unlock()
	return u.run.d.v3.files[linuxPanelApp]
}

func (u *linuxUserIntegration) connected() bool {
	e := u.run.d.currentAgentEnrollment(u.run.ctx, linuxPanelApp)
	return e.Enrollment != nil && e.Enrollment.State == applications.AgentEnrollmentStateEnrolled
}

// update renames a new image over the helper, signed by signer when there
// is one. With unreadable its signature exists and cannot be read.
func (u *linuxUserIntegration) update(t *testing.T, signer *identity.IdentityTestSigner, unreadable bool) {
	t.Helper()
	image, err := os.ReadFile(u.program)
	if err != nil {
		t.Fatal(err)
	}
	image = append(image, " updated"...)
	next := u.program + ".new"
	if err := os.WriteFile(next, image, 0o755); err != nil {
		t.Fatal(err)
	}
	sig := u.program + identity.DetachedSignatureSuffix
	if signer != nil {
		oasetup.WriteBeside(t, u.program, identity.DetachedSignatureSuffix, signer.Sign(t, image))
	} else if err := os.Remove(sig); err != nil {
		t.Fatal(err)
	}
	if unreadable {
		if err := os.Chmod(sig, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sig, 0o600) })
	}
	if err := os.Rename(next, u.program); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(image)
	u.updated = hex.EncodeToString(sum[:])
}

func (u *linuxUserIntegration) permissionsKept(t *testing.T) {
	t.Helper()
	read := u.rights.policy.ReadRule(u.subject, u.rule.Action, u.rule.Resource)
	if read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil || !read.Record.Rule.Permit {
		t.Fatalf("the person's permission after the update reads %+v", read)
	}
}

// TestLinuxUnsignedUserFolderInstallDoesNotConnect: an unsigned program in
// the per-user integrations folder with a connect.json naming this account
// stays unconnected after a discovery pass.
func TestLinuxUnsignedUserFolderInstallDoesNotConnect(t *testing.T) {
	linuxUserHome(t)
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedLinuxDecoder); err != nil {
		t.Fatal(err)
	}
	run.d.agentExcluded = func(context.Context, string, string) (bool, error) { return false, nil }
	app, panel := linuxPanelDocuments()
	program := placeLinuxUserIntegration(t, linuxPanelApp, app, nil)
	oasetup.WriteSignedBeside(t, program, oasetup.PanelManifestBeside, panel, nil)
	record := `{"format":3,"program":"` + program + `","install":"0123456789abcdef0123456789abcdef"}`
	if err := os.WriteFile(filepath.Join(filepath.Dir(program), "connect.json"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: run.f.answerer.Account, Program: identity.NormalizeSubjectProgram(program)}
	run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, "")
	run.d.discoverIntegrations(run.ctx)
	after := run.d.currentAgentEnrollment(run.ctx, linuxPanelApp)
	if after.Enrollment != nil && after.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("an unsigned per-user program connected by its install: %+v", after.Enrollment)
	}
}

// TestLinuxIntegrationOthersMayChangeIsNotRegistered: a signed helper in the
// per-user integrations folder that every account may write does not
// register through a discovery pass.
func TestLinuxIntegrationOthersMayChangeIsNotRegistered(t *testing.T) {
	signer := oasetup.ListedLinuxSigner(t)
	linuxUserHome(t)
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedLinuxDecoder); err != nil {
		t.Fatal(err)
	}
	app, _ := linuxPanelDocuments()
	program := placeLinuxUserIntegration(t, linuxPanelApp, app, &signer)
	if err := os.Chmod(program, 0o757); err != nil {
		t.Fatal(err)
	}
	run.d.discoverIntegrations(run.ctx)
	run.d.mu.Lock()
	f, registered := run.d.v3.files[linuxPanelApp]
	run.d.mu.Unlock()
	if registered {
		t.Fatalf("a helper every account may write registered: %+v", f.Source)
	}
}

// freshPackageRun is a runtime with Rights wired and the real
// registration, whose own image the listed signer signs, in an account that
// never held an app's name.
func freshPackageRun(t *testing.T, signer *identity.IdentityTestSigner) *selfRegisteredRun {
	t.Helper()
	oasetup.AsRuntime(t, oasetup.LinuxSignedProgram(t, signer))
	linuxUserHome(t)
	run := newSelfRegisteredRun(t)
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{ApplicationLogs: true})
	if err != nil {
		t.Fatal(err)
	}
	run.f.a.rights.policy.Definitions = catalog
	if err := run.f.a.rights.policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}
	if err := run.d.attachApplicationV3(run.ctx, gateway.decoder); err != nil {
		t.Fatal(err)
	}
	run.d.takeOverName = run.f.a.rights.takeOverName
	run.d.grantUnheldName = run.f.a.rights.grantUnheldName
	run.d.nameRefused = run.f.a.rights.nameRefused
	run.d.chatCarry = func(context.Context, string, string, string) error { return nil }
	run.d.imageTrust = nil
	return run
}

// installPackage places the helper of the app whose documents lie in
// adopters/<from> into the folder named folder, signed by signer when it is
// not nil, with the connect.json this account's install writes.
func installPackage(t *testing.T, folder string, from []string, signer *identity.IdentityTestSigner) string {
	t.Helper()
	documents := func(file string) []byte { return sourceFile(t, append(append([]string{"adopters"}, from...), file)...) }
	program := placeLinuxUserIntegration(t, folder, documents("application-manifest.json"), signer)
	oasetup.WriteSignedBeside(t, program, oasetup.PanelManifestBeside, documents("panel-manifest.json"), signer)
	record := `{"format":3,"program":"` + program + `","install":"0123456789abcdef0123456789abcdef"}`
	if err := os.WriteFile(filepath.Join(filepath.Dir(program), "connect.json"), []byte(record), 0o644); err != nil {
		t.Fatal(err)
	}
	return program
}

var packageDocuments = map[string][]string{
	"oa-claude-integration":   {"claude", "manifest"},
	"oa-codex-integration":    {"codex", "manifest"},
	"oa-opencode-integration": {"opencode", "integration", "manifest"},
}

// nameHolder is the program holding name's receive permit, or "".
func nameHolder(t *testing.T, run *selfRegisteredRun, name string) string {
	t.Helper()
	holder, held, err := run.f.a.rights.policy.ExclusiveHolder(run.ctx, run.d.owner, grants.ApplicationReceiveAction, "app:"+name)
	if err != nil {
		t.Fatal(err)
	}
	if !held {
		return ""
	}
	return holder.Program
}

// TestLinuxFirstPackageInstallTakesItsUnheldName: the first install of the
// three app packages, signed by the runtime's own certificate, into an
// account that never held their names, registers each helper with no
// question and writes each name's permit to it.
func TestLinuxFirstPackageInstallTakesItsUnheldName(t *testing.T) {
	signer := oasetup.ListedLinuxSigner(t)
	run := freshPackageRun(t, &signer)
	programs := map[string]string{}
	for name, from := range packageDocuments {
		programs[name] = installPackage(t, name, from, &signer)
	}
	run.d.discoverIntegrations(run.ctx)
	for name, program := range programs {
		run.d.mu.Lock()
		f, ok := run.d.v3.files[name]
		_, waiting := run.d.unconfirmed[name]
		run.d.mu.Unlock()
		if !ok || !oasetup.SamePrograms(f.Source.Program, program) || waiting {
			t.Errorf("%s is not registered: %v %+v, waits for the person %v", name, ok, f.Source, waiting)
		}
		if holder := nameHolder(t, run, name); !identity.SameSubjectProgram(holder, identity.NormalizeSubjectProgram(program)) {
			t.Errorf("%s's permit is held by %q", name, holder)
		}
	}
}

// TestLinuxPackageInAnotherAppsFolderTakesNoName: a helper whose signed
// documents name another app, or which is unsigned or signed by another
// certificate, gets no permit for the folder's name and does not register.
func TestLinuxPackageInAnotherAppsFolderTakesNoName(t *testing.T) {
	const folder = "oa-claude-integration"
	for _, c := range []struct {
		name   string
		from   []string
		signer func(t *testing.T, listed *identity.IdentityTestSigner) *identity.IdentityTestSigner
	}{
		{"opencode documents", packageDocuments["oa-opencode-integration"], func(_ *testing.T, l *identity.IdentityTestSigner) *identity.IdentityTestSigner { return l }},
		{"unsigned", packageDocuments[folder], func(*testing.T, *identity.IdentityTestSigner) *identity.IdentityTestSigner { return nil }},
		{"another certificate", packageDocuments[folder], func(t *testing.T, _ *identity.IdentityTestSigner) *identity.IdentityTestSigner {
			other := identity.IdentityTestNewSigner(t, pkix.Name{CommonName: "OA Test Stranger"}, nil, false)
			return &other
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			signer := oasetup.ListedLinuxSigner(t)
			run := freshPackageRun(t, &signer)
			installPackage(t, folder, c.from, c.signer(t, &signer))
			run.d.discoverIntegrations(run.ctx)
			if holder := nameHolder(t, run, folder); holder != "" {
				t.Fatalf("%s's name went to %q", folder, holder)
			}
			run.d.mu.Lock()
			_, ok := run.d.v3.files[folder]
			run.d.mu.Unlock()
			if ok {
				t.Fatalf("%s registered", folder)
			}
		})
	}
}

// TestLinuxRefusedNameStaysRefusedAfterInstall: after the person answered
// Never allow to an app's name, a discovery pass, a second pass as after a
// restart, and a package update write no permit.
func TestLinuxRefusedNameStaysRefusedAfterInstall(t *testing.T) {
	const name = "oa-codex-integration"
	signer := oasetup.ListedLinuxSigner(t)
	run := freshPackageRun(t, &signer)
	program := installPackage(t, name, packageDocuments[name], &signer)
	subject := rwire.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(program)}
	if err := run.f.a.rights.policy.Set(subject, grants.ApplicationReceiveAction, "app:"+name, false); err != nil {
		t.Fatal(err)
	}
	run.d.discoverIntegrations(run.ctx)
	run.d.discoverIntegrations(run.ctx)
	installPackage(t, name, packageDocuments[name], &signer)
	run.d.discoverIntegrations(run.ctx)
	if holder := nameHolder(t, run, name); holder != "" {
		t.Fatalf("a refused name went to %q", holder)
	}
}

// TestLinuxTurnedOffAppTakesNoUnheldName: an app the person turned off in
// this account gets no permit for its name from a discovery pass, though its
// signed package is installed in this account and nobody holds the name.
func TestLinuxTurnedOffAppTakesNoUnheldName(t *testing.T) {
	const name = "oa-codex-integration"
	signer := oasetup.ListedLinuxSigner(t)
	run := freshPackageRun(t, &signer)
	installPackage(t, name, packageDocuments[name], &signer)
	if err := run.d.v3.recordRemoval(run.ctx, applicationRemoval{Application: name, Title: name, RemovedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	run.d.discoverIntegrations(run.ctx)
	if holder := nameHolder(t, run, name); holder != "" {
		t.Fatalf("a turned-off app's name went to %q", holder)
	}
}

// TestLinuxInstalledNameForSelf: a helper that registers itself before a
// discovery pass takes its unheld name through the same admission. When its
// folder chain cannot be read, it takes nothing and the registration hears
// an error, so it waits for the next pass.
func TestLinuxInstalledNameForSelf(t *testing.T) {
	const name = "oa-codex-integration"
	t.Run("admitted", func(t *testing.T) {
		signer := oasetup.ListedLinuxSigner(t)
		run := freshPackageRun(t, &signer)
		program := installPackage(t, name, packageDocuments[name], &signer)
		if err := run.d.installedNameForSelf(run.ctx, name, program); err != nil {
			t.Fatal(err)
		}
		if holder := nameHolder(t, run, name); !identity.SameSubjectProgram(holder, identity.NormalizeSubjectProgram(program)) {
			t.Fatalf("the name is held by %q", holder)
		}
	})
	t.Run("chain unread", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads a folder whatever its mode")
		}
		signer := oasetup.ListedLinuxSigner(t)
		run := freshPackageRun(t, &signer)
		program := installPackage(t, name, packageDocuments[name], &signer)
		// The folder above the integrations root stays passable and stops
		// reading: the chain check cannot open it.
		lib := filepath.Join(os.Getenv("HOME"), ".local", "lib")
		if err := os.Chmod(lib, 0o311); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(lib, 0o755) })
		if err := run.d.installedNameForSelf(run.ctx, name, program); err == nil {
			t.Fatal("an unread folder chain let the registration go on")
		}
		if holder := nameHolder(t, run, name); holder != "" {
			t.Fatalf("the name went to %q", holder)
		}
	})
}
