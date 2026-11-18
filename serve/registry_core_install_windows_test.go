package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
)

func TestMachineCoreUpgradeRebindsProvenImagesWithoutCarryingKeep(t *testing.T) {
	for _, test := range []struct {
		name       string
		machine    bool
		retained   bool
		tampered   bool
		pending    bool
		mixed      bool
		lost       bool
		wantReason string
	}{
		{name: "machine installation", machine: true},
		{name: "retained machine installation", machine: true, retained: true},
		{name: "machine provenance lost with same bytes", machine: true, lost: true},
		{name: "unsigned per-user replacement", wantReason: "identity:unavailable"},
		{name: "installer bytes changed", machine: true, tampered: true, wantReason: "shipped:hash-mismatch"},
		{name: "pending declaration stays pending", machine: true, pending: true, wantReason: "approval:pending"},
		{name: "mixed unkept record needs ordinary proof", machine: true, mixed: true, wantReason: "approval:pending"},
		{name: "retained mixed unkept record needs ordinary proof", machine: true, mixed: true, retained: true, wantReason: "approval:pending"},
	} {
		t.Run(test.name, func(t *testing.T) {
			self := testProgram(t)
			bytes, err := os.ReadFile(self)
			if err != nil {
				t.Fatal(err)
			}
			provider, err := os.CreateTemp(filepath.Dir(self), "core-install-*.exe")
			if err != nil {
				t.Fatal(err)
			}
			program := provider.Name()
			t.Cleanup(func() { _ = os.Remove(program) })
			_, writeErr := provider.Write(bytes)
			if err := errors.Join(writeErr, provider.Close()); err != nil {
				t.Fatal(err)
			}

			p, d, _ := registry3LegacyFixture(t)
			if test.lost {
				p.endpointFor = func(name string) (string, error) { return fixtureProviderEndpoint(t, name) }
				p.principal, err = currentPrincipal()
				if err != nil {
					t.Fatal(err)
				}
			}
			registry3WriteLegacy(t, p.dir, registry3LegacyFile("core-image", program))
			if err := p.adoptProgramRegistrations(t.Context()); err != nil {
				t.Fatal(err)
			}
			rows, _, _, _, _, err := d.programRegistrations(t.Context())
			if err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			key := rows[0].Key
			approval := registrationProgramApproval{KeptGeneration: rows[0].Epoch, Pending: test.pending}
			if test.mixed {
				approval = registrationProgramApproval{}
			}
			previous := applicationV3Source{Program: key, FileKey: "old-signed-image", Proof: identity.ProofBound,
				Code: identity.Code{Trusted: true, Subject: "Old OA publisher", Issuer: "Old issuer"}}
			change := d.editProgramRegistration(t.Context(), func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
				s.programSources[key] = previous
				s.programApprovals[key] = approval
				if test.mixed {
					record := s.programs[key]
					record.Spec.Servers = []registration.ServerFacet{{
						Name: "mixed-host", Base: "https://host.fixture.invalid", Kind: "openai-compatible", Hosted: true, Modalities: []string{"chat"},
					}}
					s.keepProgramShape(key, record, record.Spec)
				}
				return registration.Change{Outcome: registration.OutcomeApplied, Revision: rows[0].Revision}, nil
			})
			if change.Outcome != registration.OutcomeApplied {
				t.Fatal(change)
			}
			if test.retained {
				if err := os.Remove(filepath.Join(p.dir, "core-image.json")); err != nil {
					t.Fatal(err)
				}
			}

			priorRoster, priorProof := shippedProviderImages, observeMachineCoreImage
			t.Cleanup(func() { shippedProviderImages, observeMachineCoreImage = priorRoster, priorProof })
			sum := sha256.Sum256(bytes)
			digest := hex.EncodeToString(sum[:])
			shippedProviderImages = shippedTestRecord(map[string]string{filepath.Base(program): digest})
			proofs := 0
			observeMachineCoreImage = func(ctx context.Context, runtime, image *oasetup.HeldApplicationManifest) error {
				proofs++
				if test.tampered {
					t.Fatal("a byte change reached machine custody proof")
				}
				if !identity.SameSubjectProgram(runtime.Program, self) || !identity.SameSubjectProgram(image.Program, program) {
					t.Fatalf("proof read different native program paths: %s or %s", runtime.Program, image.Program)
				}
				if !test.machine {
					return errors.New("no machine MSI component")
				}
				return errors.Join(runtime.Recheck(ctx), image.Recheck(ctx))
			}
			if test.tampered {
				if err := os.WriteFile(program, append(bytes, 1), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var reviews []shippedImageReviewCandidate
			p.shippedImagesUnresolved = func(_ context.Context, candidates []shippedImageReviewCandidate) { reviews = candidates }
			if err := p.adoptProgramRegistrations(t.Context()); err != nil {
				t.Fatal(err)
			}
			rows, _, _, _, _, err = d.programRegistrations(t.Context())
			if err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			image, _, err := d.programImage(t.Context(), key)
			if err != nil || image == nil {
				t.Fatal(image, err)
			}
			if test.wantReason != "" {
				if len(reviews) != 1 || reviews[0].Cause != test.wantReason ||
					rows[0].Verification != registration.VerificationChanged || *image != previous ||
					d.v3.programApprovals[key] != approval {
					t.Fatal(rows, *image, reviews)
				}
				return
			}
			if len(reviews) != 0 || rows[0].Verification != registration.VerificationUnverified ||
				rows[0].State != registration.StateEnabled || image.FileKey == previous.FileKey ||
				image.ImageSHA256 != digest || !image.MachineCore || proofs < 2 || d.v3.programApprovals[key].KeptGeneration != "" {
				t.Fatal(rows, *image, reviews, proofs)
			}
			before, source := rows[0], *image
			if test.lost {
				supervisor := p.lookup("core-image")
				hosts := p.nativeInferenceHosts()
				if supervisor == nil || supervisor.programUnavailable() || len(hosts) != 1 ||
					hosts[0].Name != "core-image" || hosts[0].BindingID != supervisor.file.bindingID() {
					t.Fatal("proved image was not offered before the machine authority was lost", hosts)
				}
				observeMachineCoreImage = func(context.Context, *oasetup.HeldApplicationManifest, *oasetup.HeldApplicationManifest) error {
					return errors.New("machine component removed or folder now writable")
				}
			} else if err := os.WriteFile(program, append(bytes, 1), 0600); err != nil {
				t.Fatal(err)
			}
			if err := p.adoptProgramRegistrations(t.Context()); err != nil {
				t.Fatal(err)
			}
			rows, _, _, _, _, err = d.programRegistrations(t.Context())
			if test.lost {
				current, revision, readErr := d.programImage(t.Context(), key)
				if err != nil || len(rows) != 1 || readErr != nil || current == nil || *current != source ||
					revision != before.Revision || rows[0].Epoch != before.Epoch || rows[0].State != before.State ||
					rows[0].Verification != before.Verification || rows[0].VerificationReason != before.VerificationReason ||
					!reflect.DeepEqual(rows[0].Spec, before.Spec) || len(reviews) != 0 {
					t.Fatal("unknown custody changed durable registration or asked for review", rows, current, reviews, err, readErr)
				}
				pinned, _, err := p.listPinned()
				if err != nil || len(pinned) != 1 || pinned[0].State.Readiness != wire.DeclarationReadinessNotReady ||
					pinned[0].State.Why != programUnverifiedReason {
					t.Fatal("lost machine custody did not read as unverified", pinned, err)
				}
				if supervisor := p.lookup("core-image"); supervisor == nil || !supervisor.programUnavailable() ||
					supervisor.pid() != 0 || len(p.nativeInferenceHosts()) != 0 {
					t.Fatal("lost machine custody remained eligible to launch or route")
				}
				return
			}
			if err != nil || len(rows) != 1 || rows[0].Verification != registration.VerificationChanged ||
				len(reviews) != 1 || reviews[0].Cause != "shipped:hash-mismatch" {
				t.Fatal("in-place write retained installed image admission", rows, reviews, err)
			}
		})
	}
}

func TestMachineCoreLaunchGrantsOnlyInstalledModelContext(t *testing.T) {
	self := testProgram(t)
	program := filepath.Join(filepath.Dir(self), "modelhostd.exe")
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(program, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(program) })
	_, writeErr := file.Write(binary)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	p, d, _ := registry3LegacyFixture(t)
	registry3WriteLegacy(t, p.dir, registry3LegacyFile(hostdeclaration.ProviderName, program))
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, _, _, _, _, err := d.programRegistrations(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	key := rows[0].Key
	sum := sha256.Sum256(binary)
	digest := hex.EncodeToString(sum[:])
	priorRoster, priorProof := shippedProviderImages, observeMachineCoreImage
	t.Cleanup(func() { shippedProviderImages, observeMachineCoreImage = priorRoster, priorProof })
	shippedProviderImages = shippedTestRecord(map[string]string{"modelhostd.exe": digest})
	proofs := 0
	observeMachineCoreImage = func(ctx context.Context, runtime, image *oasetup.HeldApplicationManifest) error {
		proofs++
		if !identity.SameSubjectProgram(runtime.Program, self) || !identity.SameSubjectProgram(image.Program, program) {
			t.Fatal("wrong held installation images")
		}
		return errors.Join(runtime.Recheck(ctx), image.Recheck(ctx))
	}
	d.programConfigKeyKnown = func(string) bool { return true }
	d.programConfigManaged = func(context.Context, *identity.Peer, providerConfigRegistration) error { return nil }
	var grants []string
	d.programConfigKeep = func(_ context.Context, _ string, keys []string) error { grants = append(grants, keys...); return nil }
	for _, machine := range []bool{false, true} {
		change := d.editProgramRegistration(t.Context(), func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
			record := s.programs[key]
			record.Spec.Providers[0].Services = []string{"abstraction.inference/chat@1"}
			record.Spec.Providers[0].ConfigKeys = []string{"logging.enabled"}
			s.keepProgramShape(key, record, record.Spec)
			image := s.programSources[key]
			image.MachineCore = machine
			if machine {
				image.ImageSHA256 = digest
			}
			s.keepProgramSource(key, image)
			return registration.Change{Outcome: registration.OutcomeApplied, Revision: record.Revision}, nil
		})
		if change.Outcome != registration.OutcomeApplied {
			t.Fatal(change)
		}
		rows, _, _, _, _, err = d.programRegistrations(t.Context())
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		f := registrationProviderFiles(rows[0])[0]
		f.RegistrationKey = key
		held, source, err := d.providerConfigLaunchImage(t.Context(), f)
		if !machine {
			if held != nil || !errors.Is(err, errProviderConfigProof) || len(grants) != 0 {
				t.Fatal("operator declaration gained installation config rights", source, err, grants)
			}
			continue
		}
		if err != nil || held == nil || !source.MachineCore || proofs == 0 || !slices.Equal(grants, hostdeclaration.ChatConfigKeys()) {
			t.Fatal("wrong installed-modelhost launch authority", source, err, grants, proofs)
		}
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		var retained map[appliedRule]bool
		d.programConfigReconcile = func(_ context.Context, keep map[appliedRule]bool, _ func() error) error {
			retained = keep
			return nil
		}
		want := map[appliedRule]bool{}
		for _, key := range hostdeclaration.ChatConfigKeys() {
			want[appliedRule{source.Program, host.ConfigKeyReadAction, key}] = true
		}
		if err := d.reconcileProviderConfigGrants(t.Context()); err != nil || !maps.Equal(retained, want) {
			t.Fatal("wrong installed-modelhost reconciliation authority", retained, err)
		}
	}
}
