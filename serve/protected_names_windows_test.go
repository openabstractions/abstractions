//go:build oa_identitytest && windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"golang.org/x/sys/windows"
)

// protectedRun is an integration run on a developer machine's unsigned
// runtime whose machine integrations folder lies in its install folder. The
// directory reads the production trust check, with each read counted.
type protectedRun struct {
	*unsignedRun
	install, machineRoot, accountRoot string
	trustReads                        atomic.Int32
	// trust answers a read when set; nil reads protectedNameTrust.
	trust  func(context.Context, *oasetup.HeldApplicationManifest) error
	asked  atomic.Int32
	moved  atomic.Int32
	logged *bytes.Buffer
}

func newProtectedRun(t *testing.T) *protectedRun {
	t.Helper()
	run, _ := newIntegrationRun(t)
	r := &protectedRun{unsignedRun: run, install: t.TempDir(), accountRoot: t.TempDir()}
	r.machineRoot = filepath.Join(r.install, "integrations")
	if err := os.MkdirAll(r.machineRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	oasetup.IntegrationMachineRoot = func() string { return r.machineRoot }
	oasetup.IntegrationAccountRoot = func() string { return r.accountRoot }
	identity.IdentityTestDeveloperMachine(t, true, r.install, func(string) error { return nil })
	runtimeImage := filepath.Join(r.install, "oa.exe")
	if err := os.WriteFile(runtimeImage, manifestPE([]byte(`{"runtime":"`+t.Name()+`"}`), false), 0o700); err != nil {
		t.Fatal(err)
	}
	savedName, savedVersion := oasetup.RuntimeImageName, oasetup.PackageVersion
	oasetup.RuntimeImageName = func() (string, error) { return runtimeImage, nil }
	oasetup.PackageVersion = func(*os.File) (identity.FileVersion, bool, error) { return identity.FileVersion{0, 9, 1, 0}, true, nil }
	t.Cleanup(func() { oasetup.RuntimeImageName, oasetup.PackageVersion = savedName, savedVersion })
	run.d.imageTrust = func(ctx context.Context, program string, held *oasetup.HeldApplicationManifest) error {
		r.trustReads.Add(1)
		if r.trust != nil {
			return r.trust(ctx, held)
		}
		if held == nil {
			return programImageTrust(ctx, program)
		}
		return protectedNameTrust(ctx, held)
	}
	run.d.receiveGrant = func(context.Context, rwire.Subject, func() asks.Publisher, string, identity.Code, identity.Proof) string {
		r.asked.Add(1)
		return ""
	}
	run.d.takeOverName = func(context.Context, string, rwire.Subject) (string, error) { r.moved.Add(1); return "", nil }
	r.logged = &bytes.Buffer{}
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(r.logged, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })
	return r
}

// place writes an unsigned image whose manifest names name at
// <root>\<folder>\<file>.
func (r *protectedRun) place(t *testing.T, root, folder, file, name string, variant bool) string {
	t.Helper()
	program := filepath.Join(root, folder, file)
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: name, Title: name,
		Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}})
	if err := os.WriteFile(program, manifestPE(raw, variant), 0o600); err != nil {
		t.Fatal(err)
	}
	return program
}

func (r *protectedRun) registerOwn(program string) applicationV3RegistrationChange {
	own := rwire.Subject{Account: r.subject.Account, Program: identity.NormalizeSubjectProgram(program)}
	return r.d.registerApplicationV3(r.ctx, own, fileid.Self, program, "")
}

func (r *protectedRun) catalog(t *testing.T, build, floor string, lines ...string) {
	t.Helper()
	dir := filepath.Join(r.install, "catalogs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "floor " + floor + "\n" + strings.Join(lines, "")
	if err := os.WriteFile(filepath.Join(dir, build+".sha256"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *protectedRun) revalidate(ctx context.Context, t *testing.T, name string) error {
	t.Helper()
	r.name = name
	e, _, ok := r.entry()
	if !ok {
		t.Fatalf("%s is not registered", name)
	}
	held, err := r.d.revalidateApplicationV3(ctx, fileid.Self, name, e.Revision)
	if held != nil {
		held.Close()
	}
	return err
}

var sharingViolation = func(context.Context, *oasetup.HeldApplicationManifest) error {
	return errors.Join(errors.New("the image is held by a scanner"), windows.ERROR_SHARING_VIOLATION)
}

// An unsigned program of another maker in the account's integrations folder
// registers under its own name through the ordinary question, and its trust
// is never read.
func TestUnsignedProgramInIntegrationsFolderAsksUnderOwnName(t *testing.T) {
	r := newProtectedRun(t)
	program := r.place(t, r.accountRoot, "maker", "maker.exe", "maker", false)
	if out := r.registerOwn(program); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the maker's own name was refused: %+v", out)
	}
	r.name = "maker"
	if _, f, ok := r.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, program) {
		t.Fatalf("maker did not register under its own name: %v %+v", ok, f.Source)
	}
	if r.asked.Load() != 1 || r.trustReads.Load() != 0 {
		t.Fatalf("questions %d, trust reads %d; want the ordinary question and no trust read", r.asked.Load(), r.trustReads.Load())
	}
}

// A program no authority vouches for is refused a protected name in the
// account's integrations folder and anywhere else, with no question and one
// log line naming program and name.
func TestUnvouchedProgramClaimingPackageNameRefused(t *testing.T) {
	r := newProtectedRun(t)
	const name = "oa-claude-integration"
	for _, program := range []string{
		r.place(t, r.accountRoot, name, name+".exe", name, false),
		r.place(t, t.TempDir(), "elsewhere", "helper.exe", name, true),
	} {
		r.logged.Reset()
		if out := r.registerOwn(program); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "protected_name" {
			t.Fatalf("%s claimed %s: %+v", program, name, out)
		}
		if got := strings.Count(r.logged.String(), "claimed a protected name"); got != 1 || !strings.Contains(r.logged.String(), name) {
			t.Fatalf("want one log line naming %s, got %d:\n%s", name, got, r.logged.String())
		}
	}
	r.name = name
	if _, _, ok := r.entry(); ok || r.asked.Load() != 0 {
		t.Fatalf("registered %v, questions %d; want neither", ok, r.asked.Load())
	}
}

// A program signed by another publisher is refused a protected name: the
// name needs this runtime's authority, and any signature is not enough.
func TestSignedForeignProgramClaimingPackageNameRefused(t *testing.T) {
	r := newProtectedRun(t)
	const name = "oa-codex-integration"
	program := r.place(t, t.TempDir(), name, name+".exe", name, false)
	data, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	foreign := identity.Code{Trusted: true, Organization: "Other Publisher Inc", CommonName: "Other Publisher Inc", Country: "US", Product: "Codex", OriginalName: name + ".exe"}
	identity.IdentityTestTrust(t, map[string]identity.Code{buildSHA(data): foreign})
	identity.IdentityTestPublisherKeys(t, map[string]string{buildSHA(data): "authenticode-dn-sha256:" + strings.Repeat("cd", 32)})
	saved := oasetup.ApplicationImagePublisher
	oasetup.ApplicationImagePublisher = func(f *os.File, _ string) (identity.Code, identity.Proof, string, error) {
		return identity.VerifyHeldFilePublisher(f, nil)
	}
	t.Cleanup(func() { oasetup.ApplicationImagePublisher = saved })

	if out := r.registerOwn(program); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "protected_name" {
		t.Fatalf("a foreign-signed program took %s: %+v", name, out)
	}
	if r.asked.Load() != 0 {
		t.Fatalf("a question was shown for a protected name: %d", r.asked.Load())
	}
}

// An unsigned account copy that no catalog lists does not take a machine
// integration's name: its own Register is refused, discovery keeps the
// machine registration, and no rule moves.
func TestUntrustedAccountCopyDoesNotTakeOverMachineName(t *testing.T) {
	r := newProtectedRun(t)
	machine := r.place(t, r.machineRoot, "comfyui", "comfyui.exe", "comfyui", false)
	r.d.discoverIntegrations(r.ctx)
	r.name = "comfyui"
	if _, f, ok := r.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, machine) {
		t.Fatalf("the machine integration did not register: %v %+v", ok, f.Source)
	}
	moved, asked := r.moved.Load(), r.asked.Load()
	account := r.place(t, r.accountRoot, "comfyui", "comfyui.exe", "comfyui", true)
	var lines []map[string]string
	r.d.activity = func(event, _ string, attrs map[string]string) {
		if event == registrationRefusedEvent {
			lines = append(lines, attrs)
		}
	}
	if out := r.registerOwn(account); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "protected_name" {
		t.Fatalf("the account copy took the machine name: %+v", out)
	}
	if len(lines) != 1 || lines[0]["app"] != "comfyui" || !oasetup.SamePrograms(lines[0]["program"], account) ||
		lines[0]["cause"] != errProtectedNameUntrusted.Error() {
		t.Fatalf("the refused registration wrote no Activity record with its name and cause: %v", lines)
	}
	if out := r.registerOwn(account); out.Outcome != wire.ApplicationOutcomeForbidden {
		t.Fatalf("the account copy's second try took the machine name: %+v", out)
	}
	if len(lines) != 1 {
		t.Fatalf("a second refusal of the same program and cause wrote another Activity record: %v", lines)
	}
	r.d.discoverIntegrations(r.ctx)
	if _, f, ok := r.entry(); !ok || !oasetup.SamePrograms(f.Source.Program, machine) {
		t.Fatalf("the account copy replaced the machine registration: %v %+v", ok, f.Source)
	}
	if r.moved.Load() != moved || r.asked.Load() != asked {
		t.Fatalf("rules moved %d times, questions %d", r.moved.Load()-moved, r.asked.Load()-asked)
	}
}

// A stored registration of a protected name whose image is now known
// untrusted binds nothing: revalidation refuses it with one log line, and
// the registration and its rules stay as they were.
func TestStoredUntrustedRegistrationOfPackageNameBindsNothing(t *testing.T) {
	r := newProtectedRun(t)
	r.place(t, r.machineRoot, "oa-codex-integration", "oa-codex-integration.exe", "oa-codex-integration", false)
	r.d.discoverIntegrations(r.ctx)
	r.name = "oa-codex-integration"
	before, _, ok := r.entry()
	if !ok {
		t.Fatal("the machine integration did not register")
	}
	if err := r.revalidate(r.ctx, t, "oa-codex-integration"); err != nil {
		t.Fatalf("the trusted registration does not bind: %v", err)
	}
	moved, asked := r.moved.Load(), r.asked.Load()
	r.trust = func(context.Context, *oasetup.HeldApplicationManifest) error {
		return errors.Join(oasetup.ErrImageUntrusted, errors.New("the image lost the runtime's authority"))
	}
	r.logged.Reset()
	if err := r.revalidate(r.ctx, t, "oa-codex-integration"); !errors.Is(err, errStoredNameUntrusted) {
		t.Fatalf("an untrusted stored registration bound: %v", err)
	}
	if got := strings.Count(r.logged.String(), "binds nothing"); got != 1 {
		t.Fatalf("want one log line, got %d:\n%s", got, r.logged.String())
	}
	if after, _, ok := r.entry(); !ok || after.Revision != before.Revision || after.State != before.State {
		t.Fatalf("the registration changed: %+v -> %+v", before, after)
	}
	if r.moved.Load() != moved || r.asked.Load() != asked {
		t.Fatalf("rules moved %d, questions %d", r.moved.Load()-moved, r.asked.Load()-asked)
	}
}

// A stored helper whose trust cannot be read for a while keeps its name: the
// call waits, reads again, and binds once the check answers, with no
// question and no rule moved. A helper OA's store pinned in the machine
// integrations folder binds at once.
func TestStoredHelperSurvivesUnreadableTrust(t *testing.T) {
	r := newProtectedRun(t)
	const name = "oa-opencode-integration"
	program := r.place(t, r.accountRoot, name, name+".exe", name, false)
	listed, _ := imagePin(t, program)
	r.catalog(t, "0.9.1", "0.9.1", listed+" "+name+".exe 0.9.1\n")
	r.d.discoverIntegrations(r.ctx)
	r.name = name
	before, _, ok := r.entry()
	if !ok {
		t.Fatalf("the catalogued helper did not register:\n%s", r.logged.String())
	}
	moved, asked := r.moved.Load(), r.asked.Load()
	// No catalog vouches any more, and the check fails twice.
	if err := os.Remove(filepath.Join(r.install, "catalogs", "0.9.1.sha256")); err != nil {
		t.Fatal(err)
	}
	r.trustReads.Store(0)
	r.trust = func(ctx context.Context, held *oasetup.HeldApplicationManifest) error {
		if r.trustReads.Load() <= 2 {
			return sharingViolation(ctx, held)
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(r.ctx, trustRetryRoom)
	defer cancel()
	if err := r.revalidate(ctx, t, name); err != nil {
		t.Fatalf("the helper lost its name while its trust was unreadable: %v", err)
	}
	if r.trustReads.Load() != 3 {
		t.Fatalf("trust read %d times, want 3", r.trustReads.Load())
	}
	if after, _, _ := r.entry(); after.Revision != before.Revision || r.asked.Load() != asked || r.moved.Load() != moved {
		t.Fatalf("revision %s -> %s, questions %d, rules moved %d", before.Revision, after.Revision, r.asked.Load()-asked, r.moved.Load()-moved)
	}

	// A helper pinned in the machine folder binds without a wait.
	r.place(t, r.machineRoot, "oa-codex-integration", "oa-codex-integration.exe", "oa-codex-integration", false)
	r.trust = nil
	r.d.discoverIntegrations(r.ctx)
	r.trust = sharingViolation
	r.trustReads.Store(0)
	if err := r.revalidate(ctx, t, "oa-codex-integration"); err != nil {
		t.Fatalf("the pinned machine helper waited or failed: %v", err)
	}
	if r.trustReads.Load() != 1 {
		t.Fatalf("trust read %d times, want 1", r.trustReads.Load())
	}
}

// A catalog vouches for a helper's pin only at or above the newest floor:
// once a newer catalog raises the floor above the helper, an unreadable
// trust check waits and ends with the reason.
func TestRaisedFloorVoidsKnownShortcut(t *testing.T) {
	r := newProtectedRun(t)
	const name = "oa-opencode-integration"
	program := r.place(t, r.accountRoot, name, name+".exe", name, false)
	listed, _ := imagePin(t, program)
	r.catalog(t, "0.9.1", "0.9.1", listed+" "+name+".exe 0.9.1\n")
	r.d.discoverIntegrations(r.ctx)
	r.trust = sharingViolation
	r.trustReads.Store(0)
	if err := r.revalidate(r.ctx, t, name); err != nil || r.trustReads.Load() != 1 {
		t.Fatalf("the catalogued pin did not vouch at once: %v, %d reads", err, r.trustReads.Load())
	}
	r.catalog(t, "0.9.2", "0.9.2", listed+" "+name+".exe 0.9.1\n")
	// The production check answers at once: no catalog vouches any more,
	// and the helper binds nothing without a wait.
	r.trust = nil
	r.trustReads.Store(0)
	if err := r.revalidate(r.ctx, t, name); !errors.Is(err, errStoredNameUntrusted) || r.trustReads.Load() != 1 {
		t.Fatalf("the voided pin still vouched: %v, %d reads", err, r.trustReads.Load())
	}
	// While the check cannot answer, the voided pin is no shortcut either.
	r.trust = sharingViolation
	r.trustReads.Store(0)
	ctx, cancel := context.WithTimeout(r.ctx, unreadTrustWait)
	defer cancel()
	err := r.revalidate(ctx, t, name)
	if !errors.Is(err, oasetup.ErrTrustNotRead) || !strings.Contains(err.Error(), "could not be read yet") {
		t.Fatalf("the voided pin still vouched: %v", err)
	}
	if r.trustReads.Load() < 2 {
		t.Fatalf("trust read %d times; the call did not wait and read again", r.trustReads.Load())
	}
}

// signRelease gives program OpenAbstractions' release pair, as the 0.9.0
// release signed its helpers, through the held verification the trust
// check reads.
func signRelease(t *testing.T, programs ...string) {
	t.Helper()
	codes, publishers, issuers := map[string]identity.Code{}, map[string]string{}, map[string]string{}
	for _, program := range programs {
		data, err := os.ReadFile(program)
		if err != nil {
			t.Fatal(err)
		}
		sum := buildSHA(data)
		codes[sum] = identity.Code{Trusted: true, Organization: "Open Source Developer", CommonName: "Open Source Developer Reinis Lusis", Country: "LV", OriginalName: filepath.Base(program)}
		publishers[sum], issuers[sum] = oasetup.OaReleaseSigners[0].Publisher, oasetup.OaReleaseSigners[0].Issuer
	}
	identity.IdentityTestTrust(t, codes)
	identity.IdentityTestPublisherKeys(t, publishers)
	identity.IdentityTestIssuerKeys(t, issuers)
	saved := oasetup.ApplicationImagePublisher
	oasetup.ApplicationImagePublisher = func(f *os.File, _ string) (identity.Code, identity.Proof, string, error) {
		return identity.VerifyHeldFilePublisher(f, nil)
	}
	t.Cleanup(func() { oasetup.ApplicationImagePublisher = saved })
}

// The four states a helper of a protected name is found in keep it
// connected through the production trust check, with no refusal and no
// question of their own:
//   - 0.9.0's helpers, signed with the release pair under
//     <SetupConfig>\agent-integrations, as the legacy entries 0.9.0's Panel
//     registered (testdata/update-carry-090/declarations-090.json);
//   - a .4 build's unsigned helpers in the administrator's folder;
//   - a per-account package a catalog lists;
//   - a per-account package between the core's update and its own: the new
//     core's catalog lists the package's next build, and the older catalog
//     still lists the running one at the unchanged floor;
//   - 0.9.0's helpers connected while the PC was offline, whose Keep holds
//     no release evidence: offline and online after the update, the
//     signature vouches for them and revocation unknown asks nothing.
func TestUpdateStatesKeepTheirHelpersConnected(t *testing.T) {
	t.Run("0.9.0 legacy helpers", func(t *testing.T) {
		r := newProtectedRun(t)
		raw, err := os.ReadFile(filepath.Join("testdata", "update-carry-090", "declarations-090.json"))
		if err != nil {
			t.Fatal(err)
		}
		var declarations map[string]struct{ Name, Title string }
		if err := json.Unmarshal(raw, &declarations); err != nil {
			t.Fatal(err)
		}
		folder := filepath.Join(t.TempDir(), "agent-integrations")
		programs := map[string]string{}
		for _, d := range declarations {
			programs[d.Name] = r.place(t, filepath.Dir(folder), "agent-integrations", d.Name+".exe", d.Name, false)
		}
		signRelease(t, slices.Collect(maps.Values(programs))...)
		for party, d := range declarations {
			got := r.d.register(r.ctx, r.f.panel, wire.ApplicationDescriptor{Name: d.Name, Title: d.Title, Program: programs[d.Name]})
			if got.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatalf("%s: 0.9.0's registration of %s was refused: %+v\n%s", party, d.Name, got, r.logged.String())
			}
		}
		r.expectConnected(t, len(declarations))
	})
	t.Run(".4 unsigned helpers in the administrator's folder", func(t *testing.T) {
		r := newProtectedRun(t)
		for _, name := range []string{"oa-claude-integration", "oa-codex-integration", "oa-opencode-integration"} {
			r.place(t, r.machineRoot, name, name+".exe", name, false)
		}
		r.d.discoverIntegrations(r.ctx)
		for _, name := range []string{"oa-claude-integration", "oa-codex-integration", "oa-opencode-integration"} {
			if err := r.revalidate(r.ctx, t, name); err != nil {
				t.Fatalf("%s does not bind: %v\n%s", name, err, r.logged.String())
			}
		}
		r.expectConnected(t, 3)
	})
	t.Run("a per-account package a catalog lists", func(t *testing.T) {
		r := newProtectedRun(t)
		const name = "oa-opencode-integration"
		program := r.place(t, r.accountRoot, name, name+".exe", name, false)
		listed, _ := imagePin(t, program)
		r.catalog(t, "0.9.1", "0.9.1", listed+" "+name+".exe 0.9.1\n")
		r.d.discoverIntegrations(r.ctx)
		if err := r.revalidate(r.ctx, t, name); err != nil {
			t.Fatalf("the catalogued package does not bind: %v\n%s", err, r.logged.String())
		}
		r.expectConnected(t, 1)
	})
	t.Run("between the core's update and the package's", func(t *testing.T) {
		r := newProtectedRun(t)
		const name = "oa-opencode-integration"
		program := r.place(t, r.accountRoot, name, name+".exe", name, false)
		running, _ := imagePin(t, program)
		r.catalog(t, "0.9.1", "0.9.1", running+" "+name+".exe 0.9.1\n")
		r.d.discoverIntegrations(r.ctx)
		next := r.place(t, t.TempDir(), name, name+".exe", name, true)
		nextPin, _ := imagePin(t, next)
		r.catalog(t, "0.9.2", "0.9.1", nextPin+" "+name+".exe 0.9.2\n")
		if err := r.revalidate(r.ctx, t, name); err != nil {
			t.Fatalf("the running package lost its name before its own update: %v\n%s", err, r.logged.String())
		}
		r.d.discoverIntegrations(r.ctx)
		if _, f, ok := r.entry(); !ok || f.Image != running {
			t.Fatalf("the registration changed before the package's update: %v %+v", ok, f)
		}
		r.expectConnected(t, 1)
	})
	t.Run("0.9.0 helpers connected offline", func(t *testing.T) {
		savedVerify, savedChecks := verifyAgentCachedRevocation, signerRevocationChecks
		t.Cleanup(func() { verifyAgentCachedRevocation, signerRevocationChecks = savedVerify, savedChecks })
		signerRevocationChecks = &signerRevocations{life: t.Context(),
			fetch: func(context.Context, string, string) (revocationAnswer, error) { return revocationAnswer{}, nil },
			now:   time.Now,
		}
		verifyAgentCachedRevocation = func(f *os.File) (identity.Code, identity.Proof, identity.SignerKeys, bool, error) {
			code, proof, keys, err := identity.VerifyHeldFileSigner(f, nil)
			return code, proof, keys, err == nil, err
		}
		r := newProtectedRun(t)
		names := []string{"oa-claude-integration", "oa-codex-integration", "oa-opencode-integration"}
		programs := map[string]string{}
		for _, name := range names {
			programs[name] = r.place(t, t.TempDir(), "agent-integrations", name+".exe", name, false)
		}
		signRelease(t, slices.Collect(maps.Values(programs))...)
		for _, name := range names {
			got := r.d.register(r.ctx, r.f.panel, wire.ApplicationDescriptor{Name: name, Title: name, Program: programs[name]})
			if got.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatalf("%s connected offline was refused after the update: %+v\n%s", name, got, r.logged.String())
			}
			f, err := os.Open(programs[name])
			if err != nil {
				t.Fatal(err)
			}
			code, _, _, unknown, err := agentPublisherVerdict(f, programs[name], "", true, nil)
			_ = f.Close()
			if err != nil || !code.Trusted || !unknown {
				t.Fatalf("%s: offline revocation made the helper untrusted: %+v %v %v", name, code, unknown, err)
			}
		}
		r.expectConnected(t, len(names))
	})
}

// expectConnected checks that the trust check ran for each helper, admitted
// it, and refused nothing.
func (r *protectedRun) expectConnected(t *testing.T, helpers int) {
	t.Helper()
	if int(r.trustReads.Load()) < helpers {
		t.Fatalf("the trust check ran %d times for %d helpers", r.trustReads.Load(), helpers)
	}
	for _, refusal := range []string{"claimed a protected name", "binds nothing", "could not be read yet", "does not hold the app's name"} {
		if strings.Contains(r.logged.String(), refusal) {
			t.Fatalf("a helper was refused (%q):\n%s", refusal, r.logged.String())
		}
	}
}

// trustRetryRoom gives the revalidation room for its retries past two
// sharing violations, each a few milliseconds; a minute is the load margin.
const trustRetryRoom = time.Minute

// unreadTrustWait is the caller's deadline while the trust file stays
// unreadable: long enough for at least two reads, short enough to end the test.
const unreadTrustWait = time.Second

// A stored registration's read that joins a signature check begun before
// the file's last write keeps no verdict: the next read checks the file
// again.
func TestAJoinedOlderCheckKeepsNoVerdict(t *testing.T) {
	program := filepath.Join(t.TempDir(), "oa-codex-integration.exe")
	if err := os.WriteFile(program, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	if stamp, err := readApplicationAgentStamp(program); err != nil || !stamp.witnessesEveryWrite() {
		t.Skipf("the volume keeps no change journal: %v", err)
	}
	d := &applicationDirectory{}
	d.agentImages.catalogs = &applicationAgentWatch{}
	release := make(chan struct{})
	begun := make(chan struct{})
	older := make(chan error, 1)
	go func() {
		older <- sharedImageTrust.check(t.Context(), program, func(ctx context.Context, _ string) error {
			close(begun)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	<-begun
	if err := os.WriteFile(program, []byte("second, unsigned"), 0o600); err != nil {
		t.Fatal(err)
	}
	joined := make(chan bool, 1)
	go func() {
		bound, _ := d.storedLegacyNameBinds(t.Context(), program, "oa-codex-integration")
		joined <- bound
	}()
	for {
		sharedImageTrust.mu.Lock()
		callers := 0
		if r := sharedImageTrust.running[program]; r != nil {
			callers = r.callers
		}
		sharedImageTrust.mu.Unlock()
		if callers == 2 {
			break
		}
		runtime.Gosched()
	}
	close(release)
	if err := <-older; err != nil {
		t.Fatalf("the older check: %v", err)
	}
	if !<-joined {
		t.Fatal("the joined read did not take the older check's answer")
	}
	if bound, _ := d.storedLegacyNameBinds(t.Context(), program, "oa-codex-integration"); bound {
		t.Fatal("the next read bound by a verdict the changed file never earned")
	}
}
