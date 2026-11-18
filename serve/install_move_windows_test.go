//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// movedInstall lays out a per-machine tools folder and a per-user one, both
// holding disposable copies of the test executable. The install-location
// check treats the per-user tools as OA's. The identity verifier still reads
// those files. It returns both folders and the shipped-image record.
func movedInstall(t *testing.T) (machine, user, record string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, t.Name()...)
	machine = filepath.Join(t.TempDir(), "Program Files", "OpenAbstractions", "tools")
	user = filepath.Join(t.TempDir(), "Programs", "OpenAbstractions", "tools")
	digest := sha256.Sum256(data)
	images := map[string]string{}
	for _, dir := range []string{machine, user} {
		if err := os.MkdirAll(filepath.Join(dir, installationDeclarationsDir), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"openabstractions.exe", "provider.exe", "picture.exe", "inventory.exe"} {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o700); err != nil {
				t.Fatal(err)
			}
			images[name] = hex.EncodeToString(digest[:])
		}
	}
	savedMachine, savedUser, savedSigner := standingInstallFolders, standingUserInstallFolder, standingSameSigner
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingSameSigner = savedMachine, savedUser, savedSigner
	})
	standingInstallFolders = func() []string { return []string{machine} }
	standingUserInstallFolder = func() string { return user }
	standingSameSigner = func(program string) bool { return filepath.Dir(program) == user }
	return machine, user, shippedTestRecord(images)
}

// removeInstall deletes a tools folder the way an uninstall does.
func removeInstall(t *testing.T, tools string) {
	t.Helper()
	if err := os.RemoveAll(tools); err != nil {
		t.Fatal(err)
	}
}

// The owner's 2026-11-22 move from Program Files to the per-user folder, with
// the three records the owner's PC held:
//   - modelhost, a registration with the person's Keep and no declaration
//     file, re-keys to the per-user tool and retains the original Keep;
//   - pytorch-image, a declaration Setup wrote with OA tool paths in its
//     arguments, is rewritten on disk and re-keyed;
//   - local-stores, an installation declaration on inventory.exe, joins the
//     per-user inventory.exe registration Setup already made for
//     oa-setup-picture, which stays served as it was, with no name conflict.
//
// Both cases repair the paths and log each repair. A matching native signer
// verdict lets the relocated programs serve. Unsigned replacements remain
// held for review under D11. The previously admitted per-user inventory keeps
// serving in either case.
func TestInstallMoveRepairsDeclarationsAndRegistrations(t *testing.T) {
	testInstallMoveRepairsDeclarationsAndRegistrations(t, nil)
}

func testInstallMoveRepairsDeclarationsAndRegistrations(t *testing.T, trust func(*testing.T, string)) {
	t.Helper()
	machine, user, record := movedInstall(t)
	signed := trust != nil
	if signed {
		trust(t, record)
	}
	p, d, _ := registry3LegacyFixture(t)
	t.Cleanup(func() { p.Close() })
	var logged []string
	p.report = func(err error) { logged = append(logged, err.Error()) }
	p.installation = filepath.Join(machine, installationDeclarationsDir)

	registry3WriteLegacy(t, p.dir, registry3LegacyFile("modelhost", filepath.Join(machine, "provider.exe")))
	pytorch := registry3LegacyFile("pytorch-image", filepath.Join(machine, "picture.exe"))
	pytorch.Declaration.Arguments = []string{"serve", "--runtime-program", filepath.Join(machine, "openabstractions.exe"), "--runtime=" + filepath.Join(machine, "openabstractions.exe")}
	pytorch.DeclaredBy = filepath.Join(machine, "openabstractions.exe")
	registry3WriteLegacy(t, p.dir, pytorch)
	registry3WriteLegacy(t, p.dir, registry3LegacyFile("oa-setup-picture", filepath.Join(user, "inventory.exe")))
	shipped := registry3InventoryFile("local-stores", "inventory.exe")
	for _, dir := range []string{machine, user} {
		registry3WriteLegacyRaw(t, filepath.Join(dir, installationDeclarationsDir), shipped)
	}
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows := registry3Programs(t, d); len(rows) != 4 {
		t.Fatalf("per-machine adoption: %v", rows)
	}
	// This per-user registration already serves before the move. Record its
	// exact held bytes for the unsigned fixture, as an earlier admission would.
	inventoryProgram := filepath.Join(user, "inventory.exe")
	inventoryKey := identity.NormalizeSubjectProgram(inventoryProgram)
	registry3KeptLegacyFixtureImage(t, d, inventoryProgram)
	inventoryBefore, _, err := d.programImage(t.Context(), inventoryKey)
	if err != nil || inventoryBefore == nil || !signed && inventoryBefore.ImageSHA256 == "" {
		t.Fatal("existing inventory image was not admitted", inventoryBefore, err)
	}
	// modelhost now lives only as a registration, kept by the person.
	if err := os.Remove(filepath.Join(p.dir, "modelhost.json")); err != nil {
		t.Fatal(err)
	}
	oldModelhostProgram := filepath.Join(machine, "provider.exe")
	oldModelhost := identity.NormalizeSubjectProgram(oldModelhostProgram)
	registry3KeptLegacyFixtureImage(t, d, oldModelhostProgram)
	modelhostBefore, _, err := d.programImage(t.Context(), oldModelhost)
	if err != nil || modelhostBefore == nil || !signed && modelhostBefore.ImageSHA256 == "" {
		t.Fatal("original modelhost image was not admitted", modelhostBefore, err)
	}
	if out := d.editProgramRegistration(t.Context(), func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		s.programApprovals[oldModelhost] = registrationProgramApproval{KeptGeneration: s.programs[oldModelhost].Epoch, ServedBy: filepath.Join(machine, "openabstractions.exe")}
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	}); out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	before := installMoveDeclarations(t, p)
	for name, f := range before {
		if f.Disabled || programImageMissing(f.Declaration.Program) {
			t.Fatalf("%s did not serve before the move: %s", name, f.disabledWhy)
		}
	}

	removeInstall(t, machine)
	p.installation = filepath.Join(user, installationDeclarationsDir)
	p.observeShippedImage = func(ctx context.Context, program string, prior *applicationV3Source) (registration.Verification, *applicationV3Source, func() error, func() error) {
		return observeShippedRegistrationImageAt(ctx, program, prior, filepath.Join(user, "openabstractions.exe"), record)
	}
	logged = nil
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(p.dir, "pytorch-image.json"))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk providerFile
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	runtimeProgram := filepath.Join(user, "openabstractions.exe")
	if onDisk.Declaration.Program != filepath.Join(user, "picture.exe") || onDisk.DeclaredBy != runtimeProgram ||
		onDisk.Declaration.Arguments[2] != runtimeProgram || onDisk.Declaration.Arguments[3] != "--runtime="+runtimeProgram {
		t.Fatalf("operator declaration not repaired: %+v", onDisk)
	}
	rows, _, _, _, _, err := d.programRegistrations(t.Context())
	if err != nil || len(rows) != 3 {
		t.Fatal(rows, err)
	}
	for _, row := range rows {
		if !strings.HasPrefix(row.Spec.Program, user) || row.Key != identity.NormalizeSubjectProgram(row.Spec.Program) {
			t.Fatalf("registration not moved: %s %s", row.Key, row.Spec.Program)
		}
		want, reason := registration.VerificationVerified, ""
		if !signed {
			want, reason = registration.VerificationChanged, "identity:changed"
			if row.Key == inventoryKey {
				want, reason = registration.VerificationUnverified, "identity:unverified"
			}
		}
		if row.Verification != want || row.VerificationReason != reason {
			t.Fatalf("unexpected image proof: %s %v %s", row.Spec.Program, row.Verification, row.VerificationReason)
		}
		if row.State != registration.StateEnabled {
			t.Fatalf("moved registration not enabled: %s %v", row.Spec.Program, row.State)
		}
	}
	inventoryAfter, _, err := d.programImage(t.Context(), inventoryKey)
	if err != nil || inventoryAfter == nil || *inventoryAfter != *inventoryBefore {
		t.Fatal("joined declaration changed the existing inventory image", inventoryBefore, inventoryAfter, err)
	}
	modelhost := identity.NormalizeSubjectProgram(filepath.Join(user, "provider.exe"))
	modelhostAfter, _, err := d.programImage(t.Context(), modelhost)
	if err != nil || modelhostAfter == nil || (modelhostAfter.FileKey != modelhostBefore.FileKey) != signed {
		t.Fatal("relocated modelhost image did not follow its proof", modelhostBefore, modelhostAfter, err)
	}
	if !signed && modelhostAfter.ImageSHA256 != modelhostBefore.ImageSHA256 {
		t.Fatal("unsigned replacement changed the existing image pin", modelhostBefore, modelhostAfter)
	}
	if approval := d.v3.programApprovals[modelhost]; approval.KeptGeneration == "" || approval.KeptGeneration != d.v3.programs[modelhost].Epoch || approval.ServedBy != runtimeProgram {
		t.Fatalf("the relocated modelhost lost its original Keep: %+v epoch %s", approval, d.v3.programs[modelhost].Epoch)
	}
	if _, stayed := d.v3.programApprovals[oldModelhost]; stayed {
		t.Fatal("the removed folder's approval stayed")
	}
	after := installMoveDeclarations(t, p)
	for name, program := range map[string]string{"modelhost": "provider.exe", "pytorch-image": "picture.exe", "local-stores": "inventory.exe", "oa-setup-picture": "inventory.exe"} {
		f := after[name]
		if f.Declaration.Program != filepath.Join(user, program) || programImageMissing(f.Declaration.Program) {
			t.Fatalf("%s reads %q", name, f.Declaration.Program)
		}
		held := !signed && program != "inventory.exe"
		if f.Disabled != held || held && f.disabledWhy != programChangedReason {
			t.Fatalf("%s after move: disabled %v, reason %s", name, f.Disabled, f.disabledWhy)
		}
	}
	if !reflect.DeepEqual(before["oa-setup-picture"].Declaration, after["oa-setup-picture"].Declaration) {
		t.Fatalf("Setup's per-user registration changed: %+v -> %+v", before["oa-setup-picture"].Declaration, after["oa-setup-picture"].Declaration)
	}
	repairs := 0
	for _, line := range logged {
		if strings.Contains(line, "installation moved; repaired") || strings.Contains(line, "installation moved; joined") {
			repairs++
		}
		if strings.Contains(line, "precedence") || strings.Contains(line, "facet:name") {
			t.Fatalf("name conflict after the move: %q", logged)
		}
	}
	if repairs != 4 {
		t.Fatalf("want one line for the declaration file and each of three registrations, got %q", logged)
	}

	logged = nil
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, line := range logged {
		if strings.Contains(line, "installation moved") {
			t.Fatalf("repeat start repaired again: %q", logged)
		}
	}
}

func installMoveDeclarations(t *testing.T, p *runtimeProviders) map[string]providerFile {
	t.Helper()
	files, _, err := p.readCached()
	if err != nil {
		t.Fatal(err)
	}
	served := map[string]providerFile{}
	for _, f := range servingView(files) {
		served[f.Declaration.Name] = f
	}
	return served
}

// Only a missing OA tool moves, only into the running installation's tools
// folder, and only to a file there with product standing.
func TestInstallMoveRule(t *testing.T) {
	machine, user, _ := movedInstall(t)
	p := &runtimeProviders{installation: filepath.Join(user, installationDeclarationsDir)}
	m, ok := p.installMove()
	if !ok {
		t.Fatal("per-user runtime has no repair rule")
	}
	gone := filepath.Join(machine, "provider.exe")
	if _, ok := m.path(gone); ok {
		t.Fatal("a tool that still exists moved")
	}
	removeInstall(t, machine)
	if moved, ok := m.path(gone); !ok || moved != filepath.Join(user, "provider.exe") {
		t.Fatal("removed tool did not move", moved)
	}
	if _, ok := m.path(filepath.Join(machine, "absent-from-user.exe")); ok {
		t.Fatal("a name the running tools folder lacks moved")
	}
	elsewhere := filepath.Join(t.TempDir(), "tools", "provider.exe")
	if _, ok := m.path(elsewhere); ok {
		t.Fatal("a program outside OA's install folders moved")
	}
	standingSameSigner = func(string) bool { return false }
	if _, ok := m.path(gone); ok {
		t.Fatal("moved into a per-user file without the runtime's signer")
	}
	dev := &runtimeProviders{installation: filepath.Join(t.TempDir(), installationDeclarationsDir)}
	if _, ok := dev.installMove(); ok {
		t.Fatal("a runtime outside OA's install folders repairs records")
	}
}

// A rule the person or Setup gave an OA tool at the removed folder holds at
// the moved tool; a rule at the moved tool and other programs' rules stay.
func TestInstallMoveCarriesRightsRules(t *testing.T) {
	machine, user, _ := movedInstall(t)
	r := testRights(t, t.TempDir())
	if err := r.policy.RegisterAction(ActionInventoryProvide); err != nil {
		t.Fatal(err)
	}
	old := rwire.Subject{Account: r.owner, Program: filepath.Join(machine, "inventory.exe")}
	set := func(s rwire.Subject, resource string, permit bool) {
		t.Helper()
		if err := r.policy.Set(s, ActionInventoryProvide, resource, permit); err != nil {
			t.Fatal(err)
		}
	}
	set(old, "store:chat", true)
	set(old, "store:denied", false)
	set(old, "store:kept", true)
	moved := rwire.Subject{Account: r.owner, Program: filepath.Join(user, "inventory.exe")}
	set(moved, "store:kept", false)
	other := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "tools", "inventory.exe")}
	set(other, "store:other", true)
	removeInstall(t, machine)

	m, ok := (&runtimeProviders{installation: filepath.Join(user, installationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	var logged []string
	r.repairMovedInstall(m, func(err error) { logged = append(logged, err.Error()) })
	decide := func(s rwire.Subject, resource string) rwire.DecisionOutcome {
		return r.policy.Decide(s, ActionInventoryProvide, resource).Outcome
	}
	if decide(moved, "store:chat") != rwire.DecisionOutcomePermitted || decide(moved, "store:denied") != rwire.DecisionOutcomeDenied {
		t.Fatal("rules not carried to the moved tool", logged)
	}
	if decide(moved, "store:kept") != rwire.DecisionOutcomeDenied {
		t.Fatal("an existing rule at the moved tool was replaced")
	}
	movedOther := rwire.Subject{Account: r.owner, Program: filepath.Join(user, "inventory.exe")}
	if decide(movedOther, "store:other") == rwire.DecisionOutcomePermitted {
		t.Fatal("a program outside OA's folders lent its rule")
	}
	if len(logged) != 2 {
		t.Fatalf("want one line per carried rule: %q", logged)
	}
	logged = nil
	r.repairMovedInstall(m, func(err error) { logged = append(logged, err.Error()) })
	for _, line := range logged {
		if strings.Contains(line, "carried") {
			t.Fatalf("repeat carried again: %q", logged)
		}
	}
}

func TestInstallMoveKeepsBoundHostPermitAtItsOriginalSubject(t *testing.T) {
	ctx := t.Context()
	machine, user, _ := movedInstall(t)
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	const action = inference.ActionComplete
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	r.policy.CurrentHostBinding = func(string) (string, bool) { return "fixture-binding", true }
	if err := r.policy.AdoptHostBindings(ctx, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	old := rwire.Subject{Account: r.owner, Program: filepath.Join(machine, "inventory.exe")}
	moved := rwire.Subject{Account: r.owner, Program: filepath.Join(user, "inventory.exe")}
	bound, explicit := inference.ResourceHost("binding"), inference.ResourceHost("explicit")
	rule := rwire.PolicyRule{Subject: old, Action: action, Resource: bound, Permit: true}
	if err := r.ensureAutomaticPermissions(ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: r.self(), Why: providerAddWhy}); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(old, action, explicit, true); err != nil {
		t.Fatal(err)
	}
	removeInstall(t, machine)
	move, ok := (&runtimeProviders{installation: filepath.Join(user, installationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	var reports []string
	r.repairMovedInstall(move, func(err error) { reports = append(reports, err.Error()) })
	if read, restorable := r.policy.ReadRuleForRestore(ctx, old, action, bound); read.Outcome != rwire.RuleReadOutcomeFound || restorable {
		t.Fatalf("the old host binding was lost: %+v, restorable %t", read, restorable)
	}
	if read := r.policy.ReadRule(moved, action, bound); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the bound permit reached the moved subject: %+v", read)
	}
	if read, restorable := r.policy.ReadRuleForRestore(ctx, moved, action, explicit); read.Outcome != rwire.RuleReadOutcomeFound || !restorable {
		t.Fatalf("the person rule did not move: %+v, restorable %t, reports %q", read, restorable, reports)
	}
}

// registry3WriteLegacyRaw writes an installation declaration with a bare
// program name, which only the installation reading resolves.
func registry3WriteLegacyRaw(t *testing.T, dir string, file providerFile) {
	t.Helper()
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file.Declaration.Name+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func registry3Programs(t *testing.T, d *applicationDirectory) []string {
	t.Helper()
	rows, _, _, _, _, err := d.programRegistrations(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Spec.Program)
	}
	return out
}
