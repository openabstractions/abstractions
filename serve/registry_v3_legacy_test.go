package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestShippedProviderPublisherContinuity(t *testing.T) {
	trusted := identity.Code{Trusted: true, Subject: "publisher", Issuer: "issuer", TeamID: "team", CommonName: "publisher"}
	prior := &applicationV3Source{Code: trusted}
	if !shippedPublisherContinuous(prior, trusted, identity.ProofBound, trusted, identity.ProofBound) {
		t.Fatal("continuous publisher refused")
	}
	if shippedPublisherContinuous(prior, trusted, identity.ProofBound, identity.Code{}, identity.ProofUnsigned) {
		t.Fatal("unsigned runtime vouched for signed replacement")
	}
	catalog := trusted
	catalog.Catalog = true
	if shippedPublisherContinuous(prior, catalog, identity.ProofBound, trusted, identity.ProofBound) {
		t.Fatal("catalog vouched for an embedded signer")
	}
	unidentified := trusted
	unidentified.CommonName = ""
	if shippedPublisherContinuous(prior, unidentified, identity.ProofBound, unidentified, identity.ProofBound) {
		t.Fatal("display name vouched for an unidentified embedded signer")
	}
	registeredElsewhere := trusted
	registeredElsewhere.SerialNumber = "another company"
	if shippedPublisherContinuous(prior, registeredElsewhere, identity.ProofBound, registeredElsewhere, identity.ProofBound) {
		t.Fatal("matching display name displaced a registered publisher")
	}
	if shippedPublisherContinuous(prior, identity.Code{}, identity.ProofBound, identity.Code{}, 0) {
		t.Fatal("trusted predecessor downgraded")
	}
	if shippedPublisherContinuous(nil, identity.Code{}, identity.ProofBound, trusted, identity.ProofBound) {
		t.Fatal("signed runtime accepted unsigned image")
	}
	other := trusted
	other.Issuer = "other"
	if shippedPublisherContinuous(prior, other, identity.ProofBound, identity.Code{}, 0) {
		t.Fatal("publisher changed")
	}
	if !shippedPublisherContinuous(nil, identity.Code{}, identity.ProofBound, identity.Code{}, identity.ProofBound) {
		t.Fatal("unsigned fresh-install verdict refused")
	}
}

func registry3LegacyFixture(t *testing.T) (*runtimeProviders, *applicationDirectory, string) {
	t.Helper()
	d := registration1459Directory(t, t.TempDir())
	p := &runtimeProviders{dir: t.TempDir(), installation: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"), report: func(err error) { t.Log(err) }, supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	p.registrationDirectory = func() *applicationDirectory { return d }
	return p, d, registrableSelf(t)
}

// registrableSelf is the test binary as a registration image: on Linux a
// copy in a folder root alone can change, elsewhere the binary itself.
func registrableSelf(t *testing.T) string {
	t.Helper()
	program := testProgram(t)
	if runtime.GOOS != "linux" {
		return program
	}
	return trustedpathtest.PlaceFile(t, program)
}

func registry3KeptLegacyFixtureImage(t *testing.T, d *applicationDirectory, program string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		return
	}
	ctx := t.Context()
	key := identity.NormalizeSubjectProgram(program)
	source, revision, err := d.programImage(ctx, key)
	if err != nil || source == nil {
		t.Fatal("legacy fixture source", source, err)
	}
	if source.Proof != identity.ProofUnsigned || source.ImageSHA256 != "" {
		return
	}
	held, err := openRegistryProgramImage(ctx, fileid.Self, source.Program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	pinned, err := oasetup.RegistryHeldImageSHA256(ctx, held)
	if err != nil || applicationV3HeldKey(held) != source.FileKey {
		t.Fatal("legacy fixture never proved its original bytes", err)
	}
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		row, ok := s.programRecord(key)
		if !ok || row.Revision != revision || s.programSources[key] != *source || held.Recheck(ctx) != nil {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		kept := *source
		kept.ImageSHA256 = pinned
		s.keepProgramSource(key, kept)
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: revision}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
}

func TestRegistryV3LegacyAddMissingImagePersistsWithoutIdentityEvidence(t *testing.T) {
	p, d, _ := registry3LegacyFixture(t)
	program := filepath.Join(t.TempDir(), "missing-provider.exe")
	file := registry3LegacyFile("missing-image", program)
	_, revision, err := p.readCached()
	if err != nil {
		t.Fatal(err)
	}
	if out := p.addAdmitted(t.Context(), revision, file, nil); out.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal("missing image declaration could not persist", out)
	}
	// Reload through the real strict store rather than reusing the mutated record.
	d = registration1459Directory(t, filepath.Dir(d.dir))
	p.registrationDirectory = func() *applicationDirectory { return d }
	rows, _, _, _, _, err := d.programRegistrations(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if rows[0].IdentityEvidence != registration.IdentityEvidenceNone || rows[0].Verification != registration.VerificationMissing || rows[0].VerificationReason != "identity:missing" {
		t.Fatal("missing image acquired identity evidence", rows[0])
	}
	if _, exists := d.v3.programSources[rows[0].Key]; exists {
		t.Fatal("missing image acquired retained native image proof")
	}
	list, _, err := p.list()
	if err != nil || len(list) != 1 || list[0].Readiness == wire.DeclarationReadinessReady {
		t.Fatal("missing image became ready", list, err)
	}
}

func TestRegistryV3InstalledChangedImageListsReviewUnlessOff(t *testing.T) {
	for _, mode := range []string{"review", "installed-name-off", "registry-off"} {
		t.Run(mode, func(t *testing.T) {
			p, d, program := registry3LegacyFixture(t)
			ctx := t.Context()
			const name = "installed-image"
			facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: name}
			registry3WriteLegacy(t, p.installation, registry3LegacyFile(name, program))
			if err := p.adoptProgramRegistrations(ctx); err != nil {
				t.Fatal(err)
			}
			rows, _, _, _, _, err := d.programRegistrations(ctx)
			if err != nil || len(rows) != 1 || rows[0].State != registration.StatePendingApproval || rows[0].Source != registration.SourceInstallation {
				t.Fatal("expected a pending installation record", rows, err)
			}
			first := rows[0]
			saved, _, err := d.programImage(ctx, first.Key)
			if err != nil || saved == nil || saved.FileKey == "" {
				t.Fatal("expected saved native image evidence", saved, err)
			}
			// Seed a previously kept record and its changed image reading.
			// This fixture verifies the disabled projection.
			changed := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
				observed := first
				observed.State = registration.StateEnabled
				observed.Verification, observed.VerificationReason = registration.VerificationChanged, "identity:changed"
				s.programApprovals[first.Key] = registrationProgramApproval{KeptGeneration: first.Epoch}
				s.programFacetConditions[first.Key][facet] = registrationFacetCondition{}
				s.keepProgramShape(first.Key, observed, observed.Spec)
				return registration.Change{Outcome: registration.OutcomeApplied, Revision: observed.Revision}, nil
			})
			if changed.Outcome != registration.OutcomeApplied {
				t.Fatal(changed)
			}
			wantWhy, wantInternal, wantIntent, wantRevision := programChangedReason, programChangedReason, registration.StateEnabled, first.Revision
			switch mode {
			case "installed-name-off":
				p.mu.Lock()
				_, mask, err := p.disabledDeclarations()
				if err == nil {
					err = p.setDisabledObserved(ctx, name, true, mask, nil)
				}
				p.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				wantWhy, wantInternal = "operator", ""
			case "registry-off":
				enabled := false
				off := d.changeProgramFacet(ctx, first.Revision, facet, &enabled)
				if off.Outcome != registration.OutcomeApplied {
					t.Fatal(off)
				}
				wantWhy, wantInternal, wantIntent, wantRevision = registrationDisabledReason, registrationDisabledReason, registration.StateDisabled, off.Revision
			}
			v1, _, err := p.list()
			if err != nil || len(v1) != 1 || v1[0].Why != wantWhy || v1[0].Readiness != wire.DeclarationReadinessDisabled || v1[0].DeclaredBy != oasetup.DeclaredByInstallation {
				t.Fatalf("Registry@1: %+v, %v, want disabled/%s", v1, err, wantWhy)
			}
			v2, _, err := p.listV2(t.Context())
			if err != nil || len(v2) != 1 || v2[0].State.Why != wantWhy || v2[0].State.Readiness != wire.DeclarationReadinessDisabled {
				t.Fatalf("Registry@2: %+v, %v, want disabled/%s", v2, err, wantWhy)
			}
			rows, _, _, _, _, err = d.programRegistrations(ctx)
			if err != nil || len(rows) != 1 || rows[0].Revision != wantRevision || rows[0].Epoch != first.Epoch ||
				rows[0].State != wantIntent || rows[0].Verification != registration.VerificationChanged || rows[0].VerificationReason != "identity:changed" {
				t.Fatal("Registry@3 changed while listing held image", rows, err)
			}
			image, _, err := d.programImage(ctx, first.Key)
			if err != nil || image == nil || *image != *saved {
				t.Fatal("listing did not preserve the saved image", image, err)
			}
			files, _, err := p.readCached()
			if err != nil || len(files) != 1 || !files[0].Disabled || files[0].disabledWhy != wantInternal {
				t.Fatal("routing's blocked reason changed", files, err)
			}
			p.mu.Lock()
			eligible := p.registrationBindingCurrentLocked(name, files[0].bindingID())
			p.mu.Unlock()
			if eligible {
				t.Fatal("a held provider became eligible")
			}
		})
	}
}

func TestRegistryV3LegacyPendingSiblingNeverBorrowsEnabledIntent(t *testing.T) {
	p, d, program := registry3LegacyFixture(t)
	ctx := t.Context()
	registry3WriteLegacy(t, p.dir, registry3LegacyFile("pending", program))
	registry3WriteLegacy(t, p.dir, registry3LegacyFile("enabled", program))
	if err := p.adoptProgramRegistrations(ctx); err != nil {
		t.Fatal(err)
	}
	rows, _, _, _, _, err := d.programRegistrations(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	key := rows[0].Key
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "pending"}
	// This private receiving fixture supplies an existing per-facet pending mark.
	// The scalar PROGRAM intent must not grant that target or clear its mark.
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		conditions := maps.Clone(s.programFacetConditions[key])
		conditions[facet] = registrationFacetCondition{Pending: true}
		s.programFacetConditions[key] = conditions
		record := s.programs[key]
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		record.Revision = revision
		s.programs[key] = record
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	before1, _, err := p.list()
	if err != nil {
		t.Fatal(err)
	}
	before2, _, err := p.listPinned()
	if err != nil {
		t.Fatal(err)
	}
	rows, _, _, _, _, err = d.programRegistrations(ctx)
	if err != nil || rows[0].State != registration.StateEnabled {
		t.Fatal("aggregate enabled intent", rows, err)
	}
	files, _, err := p.readCached()
	if err != nil {
		t.Fatal(err)
	}
	a := files[slicesIndexProvider(files, "pending")]
	b := files[slicesIndexProvider(files, "enabled")]
	p.mu.Lock()
	pendingEligible := p.registrationBindingCurrentLocked("pending", a.bindingID())
	enabledEligible := p.registrationBindingCurrentLocked("enabled", b.bindingID())
	p.mu.Unlock()
	if pendingEligible || !enabledEligible || !a.Disabled || b.Disabled {
		t.Fatal("target eligibility borrowed sibling intent", pendingEligible, enabledEligible, a.Disabled, b.Disabled)
	}
	enable := true
	if out := d.changeProgramFacet(ctx, rows[0].Revision, facet, &enable); out.Outcome != registration.OutcomeForbidden || out.Refusal == nil || out.Refusal.Decision != rights.RefusalDecisionPersonOnly {
		t.Fatal("pending mark cleared without person Keep", out)
	}
	after1, _, err := p.list()
	if err != nil {
		t.Fatal(err)
	}
	after2, _, err := p.listPinned()
	if err != nil {
		t.Fatal(err)
	}
	for i := range before1 {
		if string(wire.EncodeDeclarationState(&before1[i])) != string(wire.EncodeDeclarationState(&after1[i])) || string(wire.EncodePinnedDeclarationState(&before2[i])) != string(wire.EncodePinnedDeclarationState(&after2[i])) {
			t.Fatal("refused enable changed old1/2 bytes")
		}
	}
}

// registry3Programs are the programs of every registration in d.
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

func registry3LegacyFile(name, program string) providerFile {
	return providerFile{Version: providerFileVersion, Declaration: providerDeclaration{Name: name, Program: program, Arguments: []string{}, Endpoint: name, Transport: transportNative, Contracts: []string{inference.Contract}, Activation: "on_demand", Models: []string{"chat:model"}}}
}

// registry3InventoryFile is an inventory source shaped like the installer's
// local-stores declaration: no inference profile, so discovery registers it
// without an engine's Keep.
func registry3InventoryFile(name, program string) providerFile {
	f := registry3LegacyFile(name, program)
	f.Declaration.Contracts = []string{inventorySourceContract}
	f.Declaration.Models = nil
	f.Declaration.Resources = []string{"store:" + name}
	return f
}

func registry3WriteLegacy(t *testing.T, dir string, file providerFile) {
	t.Helper()
	if invalid := validProviderDeclaration(file.Declaration); invalid != "" {
		t.Fatal(invalid)
	}
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file.Declaration.Name+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryV3LegacyMixedSourceAndDisabledIntent(t *testing.T) {
	p, d, program := registry3LegacyFixture(t)
	ctx := t.Context()
	a := registry3LegacyFile("installed", program)
	a.Declaration.Contracts = []string{"abstraction.storage/inventory-source@1"}
	a.Declaration.Models = nil
	a.Declaration.Resources = []string{"store:installed"}
	b := registry3LegacyFile("operator", program)
	registry3WriteLegacy(t, p.installation, a)
	registry3WriteLegacy(t, p.dir, b)
	disabled, _ := json.Marshal([]string{"installed"})
	if err := os.WriteFile(p.disabledPath, disabled, 0600); err != nil {
		t.Fatal(err)
	}
	old, _, _, err := p.readInputsWithDisabled(true)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range old {
		if !file.Disabled {
			p.supervisors[file.Declaration.Name] = newFixtureProviderSupervisor(t, p, file)
		}
	}
	old1, _, err := p.list()
	if err != nil {
		t.Fatal(err)
	}
	old2, _, err := p.listPinned()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.adoptProgramRegistrations(ctx); err != nil {
		t.Fatal(err)
	}
	current, _, _, err := p.readWithDisabled(true)
	if err != nil {
		t.Fatal(err)
	}
	new1, _, err := p.list()
	if err != nil {
		t.Fatal(err)
	}
	new2, _, err := p.listPinned()
	if err != nil {
		t.Fatal(err)
	}
	if len(old1) != 2 || len(old2) != len(old1) || len(new1) != len(old1) || len(new2) != len(old2) {
		t.Fatalf("legacy projection row counts changed: %d/%d -> %d/%d", len(old1), len(old2), len(new1), len(new2))
	}
	if runtime.GOOS == "windows" {
		source, _, err := d.programImage(ctx, identity.NormalizeSubjectProgram(program))
		if err != nil || source == nil || source.Proof != identity.ProofUnsigned || source.ImageSHA256 != "" {
			t.Fatalf("legacy fixture lost its unpinned unsigned image: %+v %v", source, err)
		}
	}
	for i := range old1 {
		want1, want2 := old1[i], old2[i]
		if runtime.GOOS == "windows" && want1.Declaration.Name == "operator" {
			if want1.Readiness != wire.DeclarationReadinessIdle || want1.Why != "" ||
				want2.State.Readiness != wire.DeclarationReadinessIdle || want2.State.Why != "" {
				t.Fatalf("legacy operator fixture was not idle: %+v %+v", want1, want2)
			}
			want1.Readiness, want1.Why = wire.DeclarationReadinessNotReady, programUnverifiedReason
			want2.State.Readiness, want2.State.Why = want1.Readiness, want1.Why
		}
		if string(wire.EncodeDeclarationState(&want1)) != string(wire.EncodeDeclarationState(&new1[i])) ||
			string(wire.EncodePinnedDeclarationState(&want2)) != string(wire.EncodePinnedDeclarationState(&new2[i])) {
			t.Fatalf("old1/2 frame changed during adoption for %s: %+v %+v", want1.Declaration.Name, new1[i], new2[i])
		}
	}
	if runtime.GOOS == "windows" {
		supervisor := p.lookup("operator")
		if supervisor == nil || supervisor.imageBlockReason() != programUnverifiedReason || len(p.nativeInferenceHosts()) != 0 {
			t.Fatal("unpinned image was not held out of the serving routes")
		}
		supervisor.mu.Lock()
		started := supervisor.started || supervisor.child != nil
		supervisor.mu.Unlock()
		if started {
			t.Fatal("unverified legacy provider started during adoption")
		}
	}
	for _, before := range old {
		i := slicesIndexProvider(current, before.Declaration.Name)
		if i < 0 {
			t.Fatalf("missing legacy declaration: %s", before.Declaration.Name)
		}
		after := current[i]
		if !reflect.DeepEqual(before.Declaration, after.Declaration) || before.Source != after.Source || before.Disabled != after.Disabled {
			t.Fatal("legacy projection changed", before, after)
		}
	}
	rows, _, _, _, _, err := d.programRegistrations(ctx)
	if err != nil || len(rows) != 1 || rows[0].State != registration.StateEnabled {
		t.Fatal("aggregate intent", rows, err)
	}
	installed := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "installed"}
	operator := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "operator"}
	if out := d.changeProgramFacet(ctx, rows[0].Revision, installed, nil); out.Outcome != registration.OutcomeConflict {
		t.Fatal("installation removal", out)
	}
	if out := d.changeProgramFacet(ctx, rows[0].Revision, operator, nil); out.Outcome != registration.OutcomeApplied {
		t.Fatal("operator removal", out)
	}
	rows, _, _, _, _, err = d.programRegistrations(ctx)
	if err != nil || len(rows) != 1 || len(rows[0].Spec.Providers) != 1 || rows[0].Spec.Providers[0].Name != "installed" || rows[0].State != registration.StateDisabled {
		t.Fatal("unrelated installed facet", rows, err)
	}
}

func TestRegistryV3LegacyHostCommitHoldsProviderReservation(t *testing.T) {
	p, d, _ := registry3LegacyFixture(t)
	writes := 0
	d.v3.beforeWrite = func(context.Context, map[string]applicationV3Registration) error {
		writes++
		if p.mu.TryLock() {
			p.mu.Unlock()
			t.Error("the canonical host write released its provider admission before the CAS")
		}
		return nil
	}
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	file := providerFile{Version: providerFileVersion, Declaration: serverFacetCompatibility(registration.ServerFacet{
		Name: "host-commit", Base: "https://host.fixture.invalid", Kind: "openai-compatible", Hosted: true, Modalities: []string{"chat"},
	})}
	if out := p.add(revision, file); out.Outcome != wire.DeclarationEditOutcomeApplied || writes != 1 {
		t.Fatalf("canonical no-image host write: %+v, writes %d", out, writes)
	}
}

func TestRegistryV3LegacyRemoveRestoresActualFallback(t *testing.T) {
	for _, alreadyDisabled := range []bool{false, true} {
		t.Run(fmt.Sprint(alreadyDisabled), func(t *testing.T) {
			p, d, program := registry3LegacyFixture(t)
			ctx := t.Context()
			installed := registry3LegacyFile("fallback", program)
			installed.Declaration.Contracts = []string{"abstraction.storage/inventory-source@1"}
			installed.Declaration.Models = nil
			installed.Declaration.Resources = []string{"store:installed"}
			operator := registry3LegacyFile("fallback", program)
			operator.Declaration.Models = []string{"chat:operator"}
			registry3WriteLegacy(t, p.installation, installed)
			registry3WriteLegacy(t, p.dir, operator)
			if alreadyDisabled {
				if err := p.disable("fallback"); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.adoptProgramRegistrations(ctx); err != nil {
				t.Fatal(err)
			}
			_, revision, err := p.readCached()
			if err != nil {
				t.Fatal(err)
			}
			if out := p.removeAdmitted(ctx, revision, "fallback", nil); out.Outcome != wire.DeclarationEditOutcomeApplied || out.Reason != "" {
				t.Fatal(out)
			}
			files, _, err := p.readCached()
			if err != nil || len(files) != 1 || files[0].Disabled != alreadyDisabled || files[0].Source != declarationSourceInstallation || !reflect.DeepEqual(files[0].Declaration.Resources, installed.Declaration.Resources) {
				t.Fatal("actual lower-source fallback", files, err)
			}
			d = registration1459Directory(t, filepath.Dir(d.dir))
			p.registrationDirectory = func() *applicationDirectory { return d }
			if err := p.adoptProgramRegistrations(ctx); err != nil {
				t.Fatal(err)
			}
			files, _, err = p.readCached()
			if err != nil || len(files) != 1 || files[0].Disabled != alreadyDisabled || files[0].Source != declarationSourceInstallation || !reflect.DeepEqual(files[0].Declaration.Resources, installed.Declaration.Resources) {
				t.Fatal("old raw operator resurrected after restart", files, err)
			}
		})
	}
}

func TestRegistryV3LegacyMeasuredPayloadCustodyAndReclaim(t *testing.T) {
	p, d, _ := registry3LegacyFixture(t)
	ctx := t.Context()
	large := providerFile{Version: providerFileVersion, Declaration: providerDeclaration{Name: "largehost", Transport: transportHTTP, Activation: "attach", Resources: []string{"profile:chat"}, Host: &providerHost{Base: "http://127.0.0.1/" + strings.Repeat("x", registrationRecordFileLimit+1024), Kind: "openai-compatible", Hosted: true}}}
	registry3WriteLegacy(t, p.dir, large)
	if err := p.adoptProgramRegistrations(ctx); err != nil {
		t.Fatal("old directory migration", err)
	}
	if _, _, _, _, _, err := d.programRegistrations(ctx); !errors.Is(err, errRegistrationEncodedSize) {
		t.Fatal("oversize initial migration", err)
	}
	refs := d.v3.legacyProgramFiles["largehost"]
	if len(refs) != 1 || refs[0].Bytes <= registrationRecordFileLimit {
		t.Fatal("actual measured custody", refs)
	}
	oldPath := d.v3.filePath(refs[0].Revision)
	files, revision, err := p.readCached()
	if err != nil || len(files) != 1 || files[0].Declaration.Host.Base != large.Declaration.Host.Base {
		t.Fatal("old accepted host projection", err)
	}
	small := large
	copy := *large.Declaration.Host
	small.Declaration.Host = &copy
	small.Declaration.Host.Base = "http://127.0.0.1/"
	if out := p.replaceAdmitted(ctx, revision, small, nil); out.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal("measured payload return", out)
	}
	if _, _, _, _, _, err := d.programRegistrations(ctx); err != nil {
		t.Fatal("typed return after measured payload", err)
	}
	// A second bounded receiving transaction reclaims the superseded reference
	// using its actual persisted byte bound and hash, never a widened guess.
	_, revision, err = p.readCached()
	if err != nil {
		t.Fatal(err)
	}
	if out := p.replaceAdmitted(ctx, revision, small, nil); out.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal(out)
	}
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("superseded measured payload not reclaimed", err)
	}
}

func TestRegistryV3LegacyCapacityReceivingRoundTrip(t *testing.T) {
	p, d, program := registry3LegacyFixture(t)
	ctx := context.Background()
	small := registry3LegacyFile("capacity", program)
	registry3WriteLegacy(t, p.dir, small)
	if err := p.adoptProgramRegistrations(ctx); err != nil {
		t.Fatal(err)
	}
	registry3KeptLegacyFixtureImage(t, d, program)
	rows, _, _, _, _, err := d.programRegistrations(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	_, revision, err := p.readCached()
	if err != nil {
		t.Fatal(err)
	}
	large := small
	large.Declaration.Arguments = make([]string, 64)
	for i := range large.Declaration.Arguments {
		large.Declaration.Arguments[i] = strings.Repeat("x", 4096)
	}
	if invalid := validProviderDeclaration(large.Declaration); invalid != "" {
		t.Fatal("old-valid capacity fixture", invalid)
	}
	if out := p.replaceAdmitted(ctx, revision, large, nil); out.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal("old receiving large write", out)
	}
	if rows, _, _, _, _, err := d.programRegistrations(ctx); !errors.Is(err, errRegistrationEncodedSize) || len(rows) != 0 {
		t.Fatal("stale/partial typed state", rows, err)
	}
	old, revision, err := p.readCached()
	if err != nil || len(old) != 1 || !reflect.DeepEqual(old[0].Declaration.Arguments, large.Declaration.Arguments) {
		t.Fatal("large old projection", len(old), err)
	}
	d = registration1459Directory(t, filepath.Dir(d.dir))
	p.registrationDirectory = func() *applicationDirectory { return d }
	if rows, _, _, _, _, err := d.programRegistrations(ctx); !errors.Is(err, errRegistrationEncodedSize) || len(rows) != 0 {
		t.Fatal("restart lost opaque whole-state disposition", rows, err)
	}
	if out := p.replaceAdmitted(ctx, revision, small, nil); out.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal("return to admissible", out)
	}
	rows, _, _, _, _, err = d.programRegistrations(ctx)
	if err != nil || len(rows) != 1 || len(rows[0].Spec.Providers[0].Arguments) != 0 {
		t.Fatal("typed return", rows, err)
	}
}
