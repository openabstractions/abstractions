//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
)

func TestRegistryPinnedPreservesSharedMachineImageProof(t *testing.T) {
	ctx := t.Context()
	self := testProgram(t)
	dir, err := os.MkdirTemp(filepath.Dir(self), "legacy-inventory-")
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "inventoryd.exe")
	t.Cleanup(func() {
		os.Remove(program)
		os.Remove(dir)
	})
	data := []byte("inert inventory image fixture")
	if err := os.WriteFile(program, data, 0600); err != nil {
		t.Fatal(err)
	}
	p, d, _ := registry3LegacyFixture(t)
	t.Cleanup(func() { p.Close() })
	registry3WriteLegacy(t, p.installation, registry3InventoryFile("local-stores", program))
	if err := p.adoptProgramRegistrations(ctx); err != nil {
		t.Fatal(err)
	}
	key := identity.NormalizeSubjectProgram(program)
	source, _, err := d.programImage(ctx, key)
	if err != nil || source == nil || source.FileKey == "" {
		t.Fatal("initial native observation", source, err)
	}
	digest := sha256.Sum256(data)
	approved := *source
	approved.ImageSHA256 = hex.EncodeToString(digest[:])
	approved.MachineCore = true

	// The isolated registry stands in for a previously proven machine install.
	// The standard machine fixture substitutes only the MSI/ACL owner.
	oldRoster, oldObserver := shippedProviderImages, observeMachineCoreImage
	t.Cleanup(func() { shippedProviderImages, observeMachineCoreImage = oldRoster, oldObserver })
	relative := filepath.ToSlash(filepath.Join(filepath.Base(dir), filepath.Base(program)))
	shippedProviderImages = shippedTestRecord(map[string]string{relative: approved.ImageSHA256})
	observeMachineCoreImage = func(ctx context.Context, runtime, image *oasetup.HeldApplicationManifest) error {
		if !identity.SameSubjectProgram(runtime.Program, self) || !identity.SameSubjectProgram(image.Program, program) {
			return errors.New("unexpected fixture proof subjects")
		}
		return errors.Join(runtime.Recheck(ctx), image.Recheck(ctx))
	}
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		record, _ := s.programRecord(key)
		s.keepProgramSource(key, approved)
		s.programApprovals[key] = registrationProgramApproval{KeptGeneration: record.Epoch}
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}

	r, caller := registryObserverFixture(t)
	r.providers, r.operator.providers = p, p
	r.operator.credentials.owner = caller.Account
	r.operator.credentials.runtimeRights.applications = d
	p.registrationDirectory = func() *applicationDirectory { return d }
	localBefore, _, err := p.readCached()
	if err != nil || len(localBefore) != 1 {
		t.Fatal(localBefore, err)
	}
	picture := registry3LegacyFile("oa-setup-picture", program).Declaration.wire()
	current := r.DeclarationsPinned(ctx, caller)
	if change := r.DeclarePinned(ctx, caller, current.Revision, wire.PinnedDeclaration{Declaration: picture}); change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal(change)
	}
	stillApproved := func() string {
		t.Helper()
		got, revision, err := d.programImage(ctx, key)
		if err != nil || got == nil || *got != approved {
			t.Fatalf("legacy edit changed the shared image proof: got %+v, want %+v, err %v", got, approved, err)
		}
		files, _, err := p.readCached()
		i := slicesIndexProvider(files, "local-stores")
		if err != nil || i < 0 || files[i].bindingID() != localBefore[0].bindingID() ||
			files[i].Source != declarationSourceInstallation || files[i].Disabled {
			t.Fatalf("legacy edit changed its sibling's authority: %+v %v", files, err)
		}
		if got := d.v3.programApprovals[key].KeptGeneration; got != localBefore[0].Generation {
			t.Fatal("legacy edit detached the sibling from its previous Keep", got)
		}
		return revision
	}
	stillApproved()

	chat := registry3LegacyFile("oa-setup-chat-test", program).Declaration.wire()
	if edit := r.Declare(ctx, caller, r.DeclarationsPinned(ctx, caller).Revision, chat); edit.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal("registry@1 Declare", edit)
	}
	stillApproved()
	beforeReplace := r.DeclarationsPinned(ctx, caller)
	picture.Arguments = []string{"--config", filepath.Join(t.TempDir(), "picture-store.json")}
	if edit := r.ReplacePinned(ctx, caller, beforeReplace.Revision, wire.PinnedDeclaration{Declaration: picture}); edit.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal("registry@2 ReplacePinned", edit)
	}
	stillApproved()
	if edit := r.ReplacePinned(ctx, caller, beforeReplace.Revision, wire.PinnedDeclaration{Declaration: picture}); edit.Outcome != wire.DeclarationEditOutcomeConflict {
		t.Fatal("stale revision", edit)
	}
	d = registration1459Directory(t, filepath.Dir(d.dir))
	r.operator.credentials.runtimeRights.applications = d
	if err := p.adoptProgramRegistrations(ctx); err != nil {
		t.Fatal(err)
	}
	stillApproved()

	// Ordinary explicit program moves acquire a separate destination proof.
	// Neither source nor destination executable is loaded by this fixture.
	replacement := []byte("different inert image fixture")
	moved := filepath.Join(t.TempDir(), "new-image.exe")
	if err := os.WriteFile(moved, replacement, 0600); err != nil {
		t.Fatal(err)
	}
	picture.Program = moved
	if edit := r.ReplacePinned(ctx, caller, r.DeclarationsPinned(ctx, caller).Revision, wire.PinnedDeclaration{Declaration: picture}); edit.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal("program move", edit)
	}
	oldRevision := stillApproved()
	movedSource, _, err := d.programImage(ctx, identity.NormalizeSubjectProgram(moved))
	movedDigest := sha256.Sum256(replacement)
	if err != nil || movedSource == nil || movedSource.FileKey == approved.FileKey ||
		movedSource.MachineCore || movedSource.ImageSHA256 != hex.EncodeToString(movedDigest[:]) {
		t.Fatalf("move reused the old authority or omitted the new hash: %+v %v", movedSource, err)
	}

	beforeChanged := r.DeclarationsPinned(ctx, caller)
	chat.Arguments = []string{"other"}
	writer, err := os.OpenFile(program, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if edit := r.ReplacePinned(ctx, caller, beforeChanged.Revision, wire.PinnedDeclaration{Declaration: chat}); edit.Outcome != wire.DeclarationEditOutcomeUnavailable || edit.Reason != programUnverifiedReason {
		t.Fatal("unreadable image did not hold the edit", edit)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("changed inert inventory bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if edit := r.ReplacePinned(ctx, caller, beforeChanged.Revision, wire.PinnedDeclaration{Declaration: chat}); edit.Outcome != wire.DeclarationEditOutcomeConflict || edit.Reason != programChangedReason {
		t.Fatal("changed image did not stop the edit", edit)
	}
	if revision := stillApproved(); revision != oldRevision {
		t.Fatal("failed image proof changed the saved registration revision", revision)
	}
	afterChanged := r.DeclarationsPinned(ctx, caller)
	getChat := func(page wire.PinnedDeclarationList) wire.Declaration {
		t.Helper()
		i := slices.IndexFunc(page.Declarations, func(row wire.PinnedDeclarationState) bool {
			return row.State.Declaration.Name == chat.Name
		})
		if i < 0 {
			t.Fatal("shared chat declaration disappeared", page)
		}
		return page.Declarations[i].State.Declaration
	}
	if !reflect.DeepEqual(getChat(beforeChanged), getChat(afterChanged)) {
		t.Fatal("failed image proof changed the declaration")
	}
}

func TestLegacyRegistrySharedEditProtectsModelContext(t *testing.T) {
	ctx := t.Context()
	program := filepath.Join(t.TempDir(), "modelhostd.exe")
	if err := os.WriteFile(program, []byte("inert model host fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	previousModelHost := ownModelHost
	ownModelHost = func() string { return program }
	t.Cleanup(func() { ownModelHost = previousModelHost })

	p, d, _ := registry3LegacyFixture(t)
	t.Cleanup(func() { p.Close() })
	old := registry3LegacyFile("kept-image", program)
	old.Declaration.Contracts = []string{inference.ImageContract}
	old.Declaration.Models = []string{"image:fixture"}
	_, revision, err := p.readCached()
	if err != nil {
		t.Fatal(err)
	}
	if out := p.addAdmitted(ctx, revision, old, nil); out.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal(out)
	}
	key := identity.NormalizeSubjectProgram(program)
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		row, _ := s.programRecord(key)
		s.programApprovals[key] = registrationProgramApproval{KeptGeneration: row.Epoch}
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: row.Revision}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	d.programConfigKeyKnown = func(key string) bool { return key == hostdeclaration.ContextKey }
	d.programConfigKeep = func(context.Context, string, []string) error {
		t.Fatal("a legacy sibling inherited the earlier model-context Keep")
		return nil
	}
	chat := registry3LegacyFile("new-chat", program)
	_, revision, err = p.readCached()
	if err != nil {
		t.Fatal(err)
	}
	if edit := p.addAdmitted(ctx, revision, chat, nil); edit.Outcome != wire.DeclarationEditOutcomeConflict || edit.Reason != "approval:pending" {
		t.Fatal("chat facet inherited an untouched sibling's older Keep", edit)
	}
	if err := d.upgradeModelHostContext(ctx, program); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyRegistrySharedEditRefusesPendingSibling(t *testing.T) {
	ctx := t.Context()
	program := filepath.Join(t.TempDir(), "mixed-intent-provider.exe")
	if err := os.WriteFile(program, []byte("inert shared provider fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	p, d, _ := registry3LegacyFixture(t)
	t.Cleanup(func() { p.Close() })
	pending := registry3LegacyFile("pending-image", program)
	enabled := registry3LegacyFile("enabled-image", program)
	for _, file := range []providerFile{pending, enabled} {
		_, revision, err := p.readCached()
		if err != nil {
			t.Fatal(err)
		}
		if change := p.addAdmitted(ctx, revision, file, nil); change.Outcome != wire.DeclarationEditOutcomeApplied {
			t.Fatal(change)
		}
	}
	key := identity.NormalizeSubjectProgram(program)
	pendingRef, enabledRef := legacyProviderFacet(pending), legacyProviderFacet(enabled)
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		row, _ := s.programRecord(key)
		s.programFacetConditions[key][pendingRef] = registrationFacetCondition{Pending: true}
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		row.Revision = revision
		s.keepProgramShape(key, row, row.Spec)
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: revision}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}

	type mixedIntent struct {
		registryRevision, programRevision string
		pendingBinding, enabledBinding    string
		pending, enabled                  registrationFacetCondition
		approval                          registrationProgramApproval
		image                             applicationV3Source
	}
	readIntent := func() mixedIntent {
		t.Helper()
		files, revision, err := p.readCached()
		pendingIndex := slicesIndexProvider(files, pendingRef.Name)
		enabledIndex := slicesIndexProvider(files, enabledRef.Name)
		if err != nil || len(files) != 2 || pendingIndex < 0 || enabledIndex < 0 ||
			!files[pendingIndex].Disabled || files[enabledIndex].Disabled {
			t.Fatalf("fixture requires separate pending and enabled declarations: %+v %v", files, err)
		}
		if !d.lock(ctx) {
			t.Fatal("fixture registry unavailable")
		}
		defer d.unlock()
		row, found := d.v3.programRecord(key)
		approval := d.v3.programApprovals[key]
		pendingCondition := registrationConditionOf(d.v3, key, pendingRef)
		enabledCondition := registrationConditionOf(d.v3, key, enabledRef)
		if !found || row.State != registration.StateEnabled || approval.Pending || approval.Removing ||
			pendingCondition != (registrationFacetCondition{Pending: true}) || enabledCondition != (registrationFacetCondition{}) ||
			!d.v3.programPending(key, row) {
			t.Fatalf("fixture requires pending on just one facet: %+v %+v %+v %+v", row, approval, pendingCondition, enabledCondition)
		}
		return mixedIntent{
			registryRevision: revision, programRevision: row.Revision,
			pendingBinding: files[pendingIndex].bindingID(), enabledBinding: files[enabledIndex].bindingID(),
			pending: pendingCondition, enabled: enabledCondition, approval: approval, image: d.v3.programSources[key],
		}
	}

	before := readIntent()
	edited := enabled
	edited.Declaration.Arguments = []string{"changed"}
	if change := p.replaceAdmitted(ctx, before.registryRevision, edited, nil); change.Outcome != wire.DeclarationEditOutcomeConflict || change.Reason != "approval:pending" {
		t.Fatalf("legacy replacement of an enabled sibling bypassed pending state: %+v", change)
	}
	if after := readIntent(); after != before {
		t.Fatalf("refused replacement changed the revision, image or sibling intent: before %+v, after %+v", before, after)
	}
	if change := p.addAdmitted(ctx, before.registryRevision, registry3LegacyFile("another-image", program), nil); change.Outcome != wire.DeclarationEditOutcomeConflict || change.Reason != "approval:pending" {
		t.Fatalf("legacy add to the enabled program bypassed pending state: %+v", change)
	}
	if after := readIntent(); after != before {
		t.Fatalf("refused add changed the revision, image or sibling intent: before %+v, after %+v", before, after)
	}
}
