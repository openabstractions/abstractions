package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

func TestRegistryTurnOnDeclarationChecksRevisionAndRetainedAdmission(t *testing.T) {
	p, _, _ := registry3LegacyFixture(t)
	off := []byte("[\"other-engine\",\"picture-engine\"]\n")
	if err := os.WriteFile(p.disabledPath, off, 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	revision := withdrawFollowRevision(t, p)
	allow := func() error { return nil }
	if out := p.turnOnOffList(ctx, "picture-engine", "stale", allow); out.Outcome != wire.DeclarationEditOutcomeConflict || out.Revision != revision {
		t.Fatal("stale revision", out)
	}
	calls := 0
	expire := func() error {
		calls++
		if calls == 1 {
			return nil
		}
		return providerAdmissionError("forbidden")
	}
	if out := p.turnOnOffList(ctx, "picture-engine", revision, expire); out.Outcome != wire.DeclarationEditOutcomeForbidden || calls != 2 {
		t.Fatal("commit rechecks admission", out, calls)
	}
	if raw, err := os.ReadFile(p.disabledPath); err != nil || !bytes.Equal(raw, off) {
		t.Fatal("refusal changed the off list", string(raw), err)
	}
	turnedOn := p.turnOnOffList(ctx, "picture-engine", revision, allow)
	if turnedOn.Outcome != wire.DeclarationEditOutcomeApplied || turnedOn.Revision == revision || turnedOn.Revision != withdrawFollowRevision(t, p) {
		t.Fatal("turn on", turnedOn)
	}
	mask, raw, err := p.disabledDeclarations()
	if err != nil || len(mask) != 1 || !mask["other-engine"] {
		t.Fatal("turn on changed another engine", mask, err)
	}
	if again := p.turnOnOffList(ctx, "picture-engine", turnedOn.Revision, allow); again.Outcome != wire.DeclarationEditOutcomeApplied || again.Revision != turnedOn.Revision {
		t.Fatal("already on", again)
	}
	if again, err := os.ReadFile(p.disabledPath); err != nil || !bytes.Equal(again, raw) {
		t.Fatal("already-on request wrote the off list", string(again), err)
	}
}

func TestRegistryTurnOnLegacyProgramWithoutReviewStaysIneligible(t *testing.T) {
	p, _, program := registry3LegacyFixture(t)
	registry3WriteLegacy(t, p.installation, registry3LegacyFile("picture-engine", program))
	if err := p.disable("picture-engine"); err != nil {
		t.Fatal(err)
	}
	revision := withdrawFollowRevision(t, p)
	out := p.turnOnOffList(t.Context(), "picture-engine", revision, func() error { return nil })
	if out.Outcome != wire.DeclarationEditOutcomeApplied || out.Revision == revision {
		t.Fatal("turn on did not clear the legacy mask", out)
	}
	assertProviderTurnOnHeld(t, p, "picture-engine", registrationPreparingReason)
}

func TestRegistryTurnOnRestartDiscoversUnregisteredInstallationAsPending(t *testing.T) {
	p, d, program := registry3LegacyFixture(t)
	registry3WriteLegacy(t, p.installation, registry3LegacyFile("picture-engine", program))
	// This is the durable state after the mask was cleared and before
	// discovery recorded the installation.
	assertProviderTurnOnHeld(t, p, "picture-engine", registrationPreparingReason)
	if err := p.adoptAtStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "picture-engine"}
	row := providerTurnOnRecord(t, d, facet)
	if row.State != registration.StatePendingApproval || row.Source != registration.SourceInstallation {
		t.Fatal("startup admitted an unregistered installed program", row)
	}
	assertProviderTurnOnHeld(t, p, facet.Name, approvalPendingReason)
}

func TestRegistryTurnOnRechecksADeclarationAppearingAtCommit(t *testing.T) {
	p, _, program := registry3LegacyFixture(t)
	if err := p.disable("picture-engine"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	out := p.turnOnOffList(t.Context(), "picture-engine", withdrawFollowRevision(t, p), func() error {
		calls++
		if calls == 2 {
			registry3WriteLegacy(t, p.installation, registry3LegacyFile("picture-engine", program))
		}
		return nil
	})
	if out.Outcome != wire.DeclarationEditOutcomeConflict || out.Reason != "revision" {
		t.Fatal("late program lost its hold", out)
	}
	assertProviderTurnOnHeld(t, p, "picture-engine", "")
}

func TestRegistryTurnOffListAlsoHoldsServingPredecessor(t *testing.T) {
	p, _, program := registry3LegacyFixture(t)
	serving := registry3LegacyFile("picture-engine", program)
	pending := serving
	pending.RegistrationKey = "canonical"
	pending.Source = declarationSourceOperator
	pending.Disabled = true
	pending.disabledWhy = "approval:pending"
	pending.serving = &serving
	if err := p.disable("picture-engine"); err != nil {
		t.Fatal(err)
	}
	files, _, _, err := p.readProjectedDeclarations(t.Context(), true, nil, providerRegistryProjection{canonical: []providerFile{pending}})
	if err != nil || len(files) != 1 || !files[0].servingFile().Disabled {
		t.Fatal("serving predecessor escaped the off list", files, err)
	}
}

func TestRegistryTurnedOffStateHoldsPendingPredecessorAndReview(t *testing.T) {
	record := registry3Candidate(t, "picture-engine")
	record.Revision, record.Epoch = "kept-revision", "kept-epoch"
	registrations := applicationV3Registrations{
		programApprovals: map[string]registrationProgramApproval{record.Key: {
			Pending: true, Served: string(registration.EncodeRegistration(&record)), ServedImage: "kept-image",
		}},
		programSources: map[string]applicationV3Source{record.Key: {FileKey: "kept-image"}},
	}
	if _, ok := registrations.servedWhilePending(record.Key, record); !ok {
		t.Fatal("fixture's kept predecessor did not serve")
	}
	intent := programReviewIntent{off: map[string]bool{"picture-engine": true}}
	if intent.permits(programReviewReading{record: record}) {
		t.Fatal("the operator off list did not hold program review")
	}
	record.State = registration.StateDisabled
	if _, ok := registrations.servedWhilePending(record.Key, record); ok {
		t.Fatal("a disabled record served its predecessor")
	}
}

func TestRegistryTurnOnRegisteredProviderWriteFailuresKeepEveryFacetOff(t *testing.T) {
	p, d, program := registry3LegacyFixture(t)
	registry3WriteLegacy(t, p.dir, registry3LegacyFile("picture-engine", program))
	registry3WriteLegacy(t, p.dir, registry3LegacyFile("sibling-engine", program))
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "picture-engine"}
	withdrawFollowDisable(t, d, facet)
	assertProviderTurnOnHeld(t, p, "picture-engine", registrationDisabledReason)
	for _, name := range []string{"picture-engine", "other-engine"} {
		if err := p.disable(name); err != nil {
			t.Fatal(err)
		}
	}
	legacyRevision := withdrawFollowRevision(t, p)
	if out := p.turnOnOffList(ctx, facet.Name, legacyRevision, func() error { return nil }); out.Outcome != wire.DeclarationEditOutcomeConflict || out.Reason != "registration" {
		t.Fatal("off-list-only operation matched a registration", out)
	}

	on := true
	row := providerTurnOnRecord(t, d, facet)
	if out := d.changeProgramFacet(ctx, row.Revision, facet, &on); out.Outcome != registration.OutcomeApplied {
		t.Fatal("ordinary provider manager can enable the record", out)
	}
	assertProviderTurnOnHeld(t, p, facet.Name, "")

	withdrawFollowDisable(t, d, facet)
	row = providerTurnOnRecord(t, d, facet)
	turnOn := func(revision string, admit func() error) registration.Change {
		release, open := p.lockRegistrationEdit(ctx)
		if !open {
			t.Fatal("registration fence unavailable")
		}
		return d.changeProgramFacetWithRetirement(ctx, p, release, revision, facet, &on, nil, "", admit)
	}
	calls := 0
	if out := turnOn(row.Revision, func() error {
		calls++
		if calls == 1 {
			return nil
		}
		return providerAdmissionError("forbidden")
	}); out.Outcome != registration.OutcomeUnavailable || calls != 2 {
		t.Fatal("failed off-list write", out, calls)
	}
	assertProviderTurnOnHeld(t, p, facet.Name, "")
	assertProviderTurnOnHeld(t, p, "sibling-engine", registrationDisabledReason)
	if why := p.registrationReviewRefusal(ctx, facet.Name); why != "registration:off-list" {
		t.Fatal("off list refusal", why)
	}
	if unchanged := providerTurnOnRecord(t, d, facet); unchanged.State != registration.StateDisabled || unchanged.Revision != row.Revision {
		t.Fatal("failed mask write advanced the registration", unchanged)
	}

	allow := func() error { return nil }
	if out := turnOn("stale", allow); out.Outcome != registration.OutcomeConflict {
		t.Fatal("turn on accepted a stale registration revision", out)
	}
	d.v3.beforeWrite = func(context.Context, map[string]applicationV3Registration) error {
		if mask, _, err := p.disabledDeclarations(); err != nil || len(mask) != 1 || !mask["other-engine"] {
			t.Error("observed mask was not cleared before index write", mask, err)
		}
		return errors.New("fixture: index write unavailable")
	}
	if out := turnOn(row.Revision, allow); out.Outcome != registration.OutcomeUnavailable {
		t.Fatal("failed index write", out)
	}
	d.v3.beforeWrite = nil
	assertProviderTurnOnHeld(t, p, facet.Name, registrationDisabledReason)
	assertProviderTurnOnHeld(t, p, "sibling-engine", registrationDisabledReason)
	if why := p.registrationReviewRefusal(ctx, facet.Name); why != registrationDisabledReason {
		t.Fatal("disabled registration refusal", why)
	}
	if unchanged := providerTurnOnRecord(t, d, facet); unchanged.State != registration.StateDisabled || unchanged.Revision != row.Revision {
		t.Fatal("failed index write advanced the registration", unchanged)
	}
	if out := turnOn(row.Revision, allow); out.Outcome != registration.OutcomeApplied {
		t.Fatal("fresh retry", out)
	}

	newRow := providerTurnOnRecord(t, d, facet)
	if newRow.State != registration.StateEnabled || newRow.Revision == row.Revision {
		t.Fatal("retry did not enable the registration", newRow)
	}
	if err := p.disable(facet.Name); err != nil {
		t.Fatal(err)
	}
	d.v3.beforeWrite = func(context.Context, map[string]applicationV3Registration) error {
		return errors.New("fixture: an already-enabled program needs only the mask write")
	}
	if out := turnOn(newRow.Revision, allow); out.Outcome != registration.OutcomeApplied || out.Revision != newRow.Revision {
		t.Fatal("already-enabled program", out)
	}
	if mask, _, err := p.disabledDeclarations(); err != nil || len(mask) != 1 || !mask["other-engine"] {
		t.Fatal("retry did not clear just the registration's names", mask, err)
	}
}

func TestRegistryTurnOnPreservesPendingKeep(t *testing.T) {
	p, d, _ := registry3LegacyFixture(t)
	candidate, _ := withdrawFollowPending(t, d, "picture-engine")
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "picture-engine"}
	row := providerTurnOnRecord(t, d, facet)
	if err := p.disable(facet.Name); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	release, open := p.lockRegistrationEdit(ctx)
	if !open {
		t.Fatal("registration fence unavailable")
	}
	on := true
	out := d.changeProgramFacetWithRetirement(ctx, p, release, row.Revision, facet, &on, nil, "", func() error {
		t.Error("pending record reached the mask edit")
		return nil
	})
	if out.Outcome != registration.OutcomeForbidden || out.Reason != "approval" {
		t.Fatal("turn on passed a pending Keep", out)
	}
	if mask, _, err := p.disabledDeclarations(); err != nil || !mask[facet.Name] {
		t.Fatal("pending Keep lost its mask", mask, err)
	}
	if unchanged := providerTurnOnRecord(t, d, facet); unchanged.Key != candidate.Key || unchanged.State != registration.StatePendingApproval || unchanged.Revision != row.Revision {
		t.Fatal("turn on advanced the pending record", unchanged)
	}
}

func TestRegistryTurnOnMixedFacetIndexFailureRetainsEveryHold(t *testing.T) {
	for _, kind := range []registration.FacetKind{registration.FacetKindProvider, registration.FacetKindRemote} {
		t.Run(kind.String(), func(t *testing.T) { testRegistryTurnOnMixedFacets(t, kind) })
	}
}

func testRegistryTurnOnMixedFacets(t *testing.T, kind registration.FacetKind) {
	t.Helper()
	for _, failedWrite := range []int{1, 2} {
		t.Run(strconv.Itoa(failedWrite), func(t *testing.T) {
			p, d, program := registry3LegacyFixture(t)
			ctx := t.Context()
			a := registration.FacetReference{Kind: kind, Name: "masked-engine"}
			b := registration.FacetReference{Kind: kind, Name: "disabled-engine"}
			names := []string{a.Name, b.Name, "serving-engine"}
			if kind == registration.FacetKindRemote {
				exported, trust := registryRemoteFixture(t, a.Name)
				for i, name := range names {
					declaration := declarationOf(exported)
					declaration.Name = name
					declaration.Endpoint = "tls://127.0.0.1:" + strconv.Itoa(30001+i)
					declaration.Remote.ServerKeySHA256 = trust.ServerKeySHA256
					registry3WriteLegacy(t, p.dir, providerFile{Version: providerFileVersion, Declaration: declaration})
				}
			} else {
				for _, name := range names {
					registry3WriteLegacy(t, p.dir, registry3LegacyFile(name, program))
				}
			}
			if err := p.adoptProgramRegistrations(ctx); err != nil {
				t.Fatal(err)
			}
			row := providerTurnOnRecord(t, d, a)
			if row.State != registration.StateEnabled {
				t.Fatal("expected an enabled mixed record", row)
			}
			if out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
				s.programFacetConditions[row.Key][b] = registrationFacetCondition{Disabled: true}
				return registration.Change{Outcome: registration.OutcomeApplied, Revision: row.Revision}, nil
			}); out.Outcome != registration.OutcomeApplied {
				t.Fatal(out)
			}
			if err := p.disable(a.Name); err != nil {
				t.Fatal(err)
			}
			on := true
			enable := func(revision string) registration.Change {
				t.Helper()
				release, open := p.lockRegistrationEdit(ctx)
				if !open {
					t.Fatal("registration fence unavailable")
				}
				return d.changeProgramFacetWithRetirement(ctx, p, release, revision, a, &on, nil, "", func() error { return nil })
			}
			writes := 0
			d.v3.beforeWrite = func(context.Context, map[string]applicationV3Registration) error {
				writes++
				if writes == failedWrite {
					return errors.New("fixture: index write unavailable")
				}
				return nil
			}
			if out := enable(row.Revision); out.Outcome != registration.OutcomeUnavailable || writes != failedWrite {
				t.Fatal("failed index write", out, writes)
			}
			d.v3.beforeWrite = nil
			aHold := registrationDisabledReason
			if failedWrite == 1 {
				aHold = ""
			}
			assertProviderTurnOnHeld(t, p, a.Name, aHold)
			assertProviderTurnOnHeld(t, p, b.Name, registrationDisabledReason)
			assertProviderTurnOnUnheld(t, p, "serving-engine")
			if out := enable(providerTurnOnRecord(t, d, a).Revision); out.Outcome != registration.OutcomeApplied {
				t.Fatal("retry", out)
			}
			if mask, _, err := p.disabledDeclarations(); err != nil || mask[a.Name] {
				t.Fatal("retry left the mask", mask, err)
			}
			assertProviderTurnOnUnheld(t, p, a.Name)
			assertProviderTurnOnUnheld(t, p, b.Name)
		})
	}
}

func TestRegistryTurnOnLegacyDeclareAppliesWithoutClearingTheMask(t *testing.T) {
	r, caller := registryObserverFixture(t)
	p := r.providers
	p.installation = t.TempDir()
	d := registration1459Directory(t, t.TempDir())
	p.registrationDirectory = func() *applicationDirectory { return d }
	name := "held-engine"
	program := filepath.Join(t.TempDir(), "inert-provider.exe")
	if err := os.WriteFile(program, []byte("inert declaration fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	program = trustedpathtest.PlaceFile(t, program)
	f := registry3LegacyFile(name, program)
	registry3WriteLegacy(t, p.installation, f)
	if err := p.disable(name); err != nil {
		t.Fatal(err)
	}
	_, raw, err := p.disabledDeclarations()
	if err != nil {
		t.Fatal(err)
	}
	revision := withdrawFollowRevision(t, p)
	if out := r.Declare(t.Context(), caller, revision, f.Declaration.wire()); out.Outcome != wire.DeclarationEditOutcomeApplied ||
		out.Reason != "disabled" || out.Revision == revision || out.Revision != withdrawFollowRevision(t, p) {
		t.Fatal("legacy Declare did not apply as disabled", out)
	}
	if after, err := os.ReadFile(p.disabledPath); err != nil || !bytes.Equal(raw, after) {
		t.Fatal("legacy Declare changed the mask", err)
	}
	assertProviderTurnOnHeld(t, p, name, "")

	independentProgram := filepath.Join(t.TempDir(), "independent-provider.exe")
	if err := os.WriteFile(independentProgram, []byte("independent declaration fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	independentProgram = trustedpathtest.PlaceFile(t, independentProgram)
	independent := registry3LegacyFile(name, independentProgram)
	if out := r.Declare(t.Context(), caller, withdrawFollowRevision(t, p), independent.Declaration.wire()); out.Outcome != wire.DeclarationEditOutcomeApplied ||
		out.Reason != "" {
		t.Fatal("independent operator declaration did not use the normal path", out)
	}
	files, _, err := p.readCached()
	i := slicesIndexProvider(files, name)
	if err != nil || i < 0 || !oasetup.SamePrograms(files[i].Declaration.Program, independentProgram) || files[i].Disabled || p.lookup(name) == nil {
		t.Fatal("the installed mask reached the independent declaration", files, err)
	}
	intent, release, err := p.lockProgramReviewIntent(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release()
	if intent.off[name] {
		t.Fatal("installed mask prevented normal program review of the independent declaration")
	}
	if after, err := os.ReadFile(p.disabledPath); err != nil || !bytes.Equal(raw, after) {
		t.Fatal("independent declaration changed the installed mask", err)
	}
	if out := r.Withdraw(t.Context(), caller, withdrawFollowRevision(t, p), name); out.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal("could not withdraw the independent declaration", out)
	}
	assertProviderTurnOnHeld(t, p, name, "")
	installed, _, err := p.readCached()
	i = slicesIndexProvider(installed, name)
	if err != nil || i < 0 || installed[i].Source != declarationSourceInstallation || installed[i].Declaration.Program != "" || p.lookup(name) != nil {
		t.Fatal("the installed fallback did not stay masked", installed, err)
	}
}

func TestRegistryTurnOnMaskRequiresCompleteAndDistinctNativeImage(t *testing.T) {
	p, _, _ := registry3LegacyFixture(t)
	program := filepath.Join(t.TempDir(), "installed.exe")
	if err := os.WriteFile(program, []byte("installed image fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(filepath.Dir(program), "alias.exe")
	if err := os.Link(program, alias); err != nil {
		t.Fatal(err)
	}
	distinct := filepath.Join(t.TempDir(), "distinct.exe")
	if err := os.WriteFile(distinct, []byte("independent image fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	file := registry3LegacyFile("held-engine", program)
	registry3WriteLegacy(t, p.installation, file)
	read := func() providerReadEvidence {
		t.Helper()
		var evidence providerReadEvidence
		if _, _, _, err := p.readInputsWithDisabledObserved(true, &evidence); err != nil {
			t.Fatal(err)
		}
		return evidence
	}
	evidence := read()
	file.Declaration.Program = alias
	if held, source := evidence.readDeclarationMask(t.Context(), file.Declaration, providerFile{}); !held || source != declarationSourceInstallation {
		t.Fatal("a second name for the installed image escaped its mask", held, source)
	}
	file.Declaration.Program = distinct
	if held, _ := evidence.readDeclarationMask(t.Context(), file.Declaration, providerFile{}); held {
		t.Fatal("a verified distinct local image lost its independence")
	}
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	if held, _ := evidence.readDeclarationMask(t.Context(), file.Declaration, providerFile{}); !held {
		t.Fatal("an unresolved lower image released a held name")
	}
	if err := os.WriteFile(filepath.Join(p.installation, "unreadable.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	evidence = read()
	if held, _ := evidence.readDeclarationMask(t.Context(), file.Declaration, providerFile{}); !held {
		t.Fatal("an incomplete lower snapshot released a held name")
	}
}

func TestRegistryTurnOnLegacyDeclareRechecksLowerImageAfterCapture(t *testing.T) {
	p, _, _ := registry3LegacyFixture(t)
	dir := t.TempDir()
	lowerPath := filepath.Join(dir, "product.exe")
	program := filepath.Join(dir, "declared.exe")
	for path, marker := range map[string]string{lowerPath: "product fixture", program: "declared fixture"} {
		if err := os.WriteFile(path, []byte(marker), 0600); err != nil {
			t.Fatal(err)
		}
	}
	placed := trustedpathtest.PlaceTree(t, dir)
	lowerPath, program = filepath.Join(placed, filepath.Base(lowerPath)), filepath.Join(placed, filepath.Base(program))
	const name = "held-engine"
	product := registry3LegacyFile(name, lowerPath)
	product.Source = declarationSourceProduct
	p.products = func(context.Context) []providerFile { return []providerFile{product} }
	p.productDeclarations()
	if err := p.disable(name); err != nil {
		t.Fatal(err)
	}
	var before providerReadEvidence
	_, inputsRevision, mask, err := p.readInputsWithDisabledObserved(true, &before)
	if err != nil {
		t.Fatal(err)
	}
	file := registry3LegacyFile(name, program)
	if held, _ := before.readDeclarationMask(t.Context(), file.Declaration, providerFile{}); held {
		t.Fatal("the images must start out independent")
	}
	revision := withdrawFollowRevision(t, p)
	ctx := context.WithValue(t.Context(), declarationMaskKey{}, declarationMaskEdit{})
	checks := 0
	admit := func() error {
		checks++
		if checks != 2 {
			return nil
		}
		// Commit admission runs after native image capture. Make the live
		// product observation name the held image without modifying that
		// file, the operator declaration bytes, or the mask.
		product.Declaration.Program = program
		p.forgetProducts()
		p.productDeclarations()
		if _, current, _, err := p.readInputsWithDisabled(true); err != nil || current != inputsRevision {
			t.Error("the lower image change must preserve the declaration revision", current, err)
		}
		return nil
	}
	out, _ := p.declareAdmitted(ctx, revision, file, admit, false)
	if out.Outcome != wire.DeclarationEditOutcomeApplied || out.Reason != "disabled" || out.Revision == revision || checks != 2 {
		t.Fatal("Declare reused the lower image decision from before capture", out, checks)
	}
	if after, err := os.ReadFile(p.disabledPath); err != nil || !bytes.Equal(mask, after) {
		t.Fatal("Declare changed the person's mask", err)
	}
	files, _, err := p.readCached()
	i := slicesIndexProvider(files, name)
	if err != nil || i < 0 || !files[i].Disabled || files[i].Source != declarationSourceProduct || p.lookup(name) != nil {
		t.Fatal("Declare stored the obsolete operator provenance", files, err)
	}
}

func TestRegistryTurnOnVerbatimProductDeclareRemainsMasked(t *testing.T) {
	r, caller := registryObserverFixture(t)
	p := r.providers
	d := registration1459Directory(t, t.TempDir())
	p.registrationDirectory = func() *applicationDirectory { return d }
	entry := iwire.HostEntry{Name: "ollama", Kind: "ollama", Base: "http://127.0.0.1:1", Profiles: []string{"chat"}}
	file := newHostFile(entry, "fixture product")
	file.Source = declarationSourceProduct
	p.products = func(context.Context) []providerFile { return []providerFile{file} }
	if err := p.disable(entry.Name); err != nil {
		t.Fatal(err)
	}
	revision := r.Declarations(t.Context(), caller).Revision
	out := r.Declare(t.Context(), caller, revision, file.Declaration.wire())
	if out.Outcome != wire.DeclarationEditOutcomeApplied || out.Reason != "disabled" || out.Revision == revision {
		t.Fatal("verbatim Declare released the product", out)
	}
	assertProviderTurnOnHeld(t, p, entry.Name, "")
}

func assertProviderTurnOnHeld(t *testing.T, p *runtimeProviders, name, reason string) {
	t.Helper()
	files, _, err := p.readCached()
	i := slicesIndexProvider(files, name)
	if err != nil || i < 0 || !files[i].Disabled || files[i].disabledWhy != reason {
		t.Fatal("expected held provider", name, reason, files, err)
	}
}

func assertProviderTurnOnUnheld(t *testing.T, p *runtimeProviders, name string) {
	t.Helper()
	files, _, err := p.readCached()
	i := slicesIndexProvider(files, name)
	if err != nil || i < 0 || files[i].Disabled {
		t.Fatal("expected unheld provider", name, files, err)
	}
}

func providerTurnOnRecord(t *testing.T, d *applicationDirectory, facet registration.FacetReference) registration.Registration {
	t.Helper()
	rows, _, _, _, _, err := d.programRegistrations(t.Context())
	i := slices.IndexFunc(rows, func(row registration.Registration) bool { return registrationHasFacet(row.Spec, facet) })
	if err != nil || i < 0 {
		t.Fatal("expected registration", facet, rows, err)
	}
	return rows[i]
}
