package setup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

func pyTorchFixture(t *testing.T) (Journal, State, Artifact, string, string) {
	t.Helper()
	testSetupHome(t)
	zip, a := archiveFixture(t, archiveEntry{name: "python/python.exe", data: "fixture input"}, archiveEntry{name: "source/infer/fixture.py", data: "fixture source"}, archiveEntry{name: "wheels/fixture.whl", data: "fixture wheel"})
	a.InstallIdentity = "pt"
	fixturePackagePins("pytorch-engine", &a)
	// Setup installs PyTorch from an OpenAbstractions release asset.
	a.URL = "https://github.com/openabstractions/redist/releases/download/v0.8.0/pytorch-inputs.zip"
	a.SourceArchiveURL = a.URL[:strings.LastIndex(a.URL, "/")+1] + "pytorch-source.zip"
	c := fixtureCatalog()
	for i := range c.Components {
		if c.Components[i].ID == "pytorch-engine" {
			c.Components[i].Artifact = &a
		}
	}
	j, err := DefaultJournal()
	if err != nil {
		t.Fatal(err)
	}
	j.catalogOverride = &c
	plan, err := c.Plan([]AppID{PyTorch})
	if err != nil {
		t.Fatal(err)
	}
	state, err := j.SavePlan(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	inputs, component, _, _, err := pyTorchFolders(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := InstallArchive(context.Background(), a, zip, inputs); err != nil {
		t.Fatal(err)
	}
	state.Effects["pytorch-engine"] = Effect{Phase: Staged, StagedPath: zip, Revision: 1}
	writePyTorchState(t, j, state)
	return j, state, a, inputs, component
}

func writePyTorchState(t *testing.T, j Journal, state State) {
	t.Helper()
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(j.Path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func writePyTorchReady(t *testing.T, root string) {
	t.Helper()
	path, profile, err := pyTorchRuntime().sandbox(root)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sandbox.Manifest{Format: 2, Profile: profile, Phase: sandbox.PhaseReady, SID: "fixture-only-sid"})
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	placePackageRuntime(t, pyTorchRuntime(), root)
}

// placePackageRuntime writes each runtime file the package's build for this
// computer lists, at its size, as the provider's install places it.
func placePackageRuntime(t *testing.T, rt stagedRuntime, root string) {
	t.Helper()
	m, err := packageManifest(rt.provider, rt.pkg)
	if err != nil {
		t.Fatal(err)
	}
	sizes := map[string]int64{}
	for _, b := range m.Builds {
		if b.Runtime != nil {
			for _, f := range b.Runtime.Files {
				sizes[f.Path] = f.Size
			}
		}
	}
	for _, missing := range rt.missingRuntime(root) {
		path := filepath.Join(root, filepath.FromSlash(missing))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, make([]byte, sizes[missing]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPyTorchOwnershipAllocationRetryAndLostReply(t *testing.T) {
	for _, kind := range []string{"foreign", "fresh", "interrupted", "ready-lost-reply", "replaced", "cas-refused"} {
		t.Run(kind, func(t *testing.T) {
			j, state, a, inputs, root := pyTorchFixture(t)
			r := NewRunner(j, nil)
			calls := 0
			old := pyTorchCLI
			pyTorchCLI = func(_ context.Context, args ...string) error {
				calls++
				if !slices.Equal(args, []string{"setup", "install", "--root", root, "--python-home", filepath.Join(inputs, "python"), "--wheels", filepath.Join(inputs, "wheels"), "--source", filepath.Join(inputs, "source", "infer"), "--state", filepath.Join(chosenHome.Load().home.Data, "OA", "p", "pt")}) {
					t.Fatalf("mutable command: %v", args)
				}
				current, _ := j.Load(context.Background())
				if err := stagedRootMatches(current.Effects["pytorch-engine"], root); err != nil {
					t.Fatal("CLI preceded durable root ownership", err)
				}
				writePyTorchReady(t, root)
				return nil
			}
			t.Cleanup(func() { pyTorchCLI = old })
			if kind != "fresh" && kind != "cas-refused" {
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
				if kind != "foreign" {
					key, err := identity.FileKey(root)
					if err != nil {
						t.Fatal(err)
					}
					e := state.Effects["pytorch-engine"]
					e.ComponentRootKey = key
					state.Effects["pytorch-engine"] = e
					writePyTorchState(t, j, state)
				}
				if kind == "ready-lost-reply" {
					writePyTorchReady(t, root)
				}
				if kind == "replaced" {
					if err := os.Rename(root, root+"-original"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(root, 0700); err != nil {
						t.Fatal(err)
					}
				}
			}
			if kind == "cas-refused" {
				changed := state
				changed.ApprovedPlanID = "changed"
				writePyTorchState(t, j, changed)
			}
			got, err := r.installStagedRuntime(context.Background(), pyTorchRuntime(), state, a, inputs, false)
			success := kind == "fresh" || kind == "ready-lost-reply"
			if (err == nil) != success {
				t.Fatalf("%s outcome: %v", kind, err)
			}
			wantCalls := 0
			if kind == "fresh" {
				wantCalls = 1
			}
			if calls != wantCalls {
				t.Fatalf("%s CLI calls %d", kind, calls)
			}
			if success && got.Effects["pytorch-engine"].ComponentRootKey == "" {
				t.Fatal("ownership was lost")
			}
			if kind == "interrupted" || kind == "ready-lost-reply" {
				r.featureCheck = func() (FeatureStatus, error) { return FeatureStatus{Installed: true}, nil }
				before, readErr := os.ReadFile(j.Path)
				if readErr != nil {
					t.Fatal(readErr)
				}
				_, err := r.Retry(context.Background(), "pytorch-engine")
				if kind == "interrupted" {
					want := "The files in " + root + " can't be safely reused, so nothing was changed."
					if err == nil || err.Error() != want {
						t.Fatalf("interrupted same-root retry: %v", err)
					}
				} else if err != nil {
					t.Fatalf("Ready same-root readback: %v", err)
				}
				after, readErr := os.ReadFile(j.Path)
				if calls != 0 || readErr != nil || string(after) != string(before) {
					t.Fatalf("same-root retry wrote journal state or called the CLI: calls=%d, %v", calls, readErr)
				}
			}
			if kind == "cas-refused" {
				if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("changed approval allocated root", err)
				}
			} else if _, err := os.Stat(root); err != nil {
				t.Fatal("unconfirmed root was deleted", err)
			}
		})
	}
}

func TestPyTorchAllocationCASRefusalPreservesUnrecordedRoot(t *testing.T) {
	j, state, _, _, root := pyTorchFixture(t)
	changed := state
	changed.ApprovedPlanID = "changed"
	writePyTorchState(t, j, changed)
	if _, _, err := j.allocateStagedRoot(context.Background(), pyTorchComponent, state, root); err == nil {
		t.Fatal("allocation accepted changed approval")
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatal("unrecorded root was deleted", err)
	}
	current, err := j.Load(context.Background())
	if err != nil || current.Effects["pytorch-engine"].ComponentRootKey != "" {
		t.Fatal("failed CAS adopted root", err)
	}
}

// A removal mark an earlier release saved refuses Retry until it is settled.
func TestPyTorchRetryRefusesASavedRemovalMark(t *testing.T) {
	j, state, _, _, root := pyTorchFixture(t)
	state, _, err := j.allocateStagedRoot(context.Background(), pyTorchComponent, state, root)
	if err != nil {
		t.Fatal(err)
	}
	effect := state.Effects["pytorch-engine"]
	effect.Removing = true
	state.Effects["pytorch-engine"] = effect
	writePyTorchState(t, j, state)
	r := NewRunner(j, nil)
	r.featureCheck = func() (FeatureStatus, error) { return FeatureStatus{Installed: true}, nil }
	old := pyTorchCLI
	pyTorchCLI = func(_ context.Context, args ...string) error {
		t.Fatal("a removing retry ran the CLI", args)
		return nil
	}
	t.Cleanup(func() { pyTorchCLI = old })
	before, err := os.ReadFile(j.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Retry(context.Background(), "pytorch-engine"); err == nil {
		t.Fatal("Removing installation retried")
	}
	after, err := os.ReadFile(j.Path)
	if err != nil || string(before) != string(after) {
		t.Fatal("refused retry changed ownership", err)
	}
}

func TestPyTorchRemovingIntentRefusesCheckedActivation(t *testing.T) {
	j, state, _, _, root := pyTorchFixture(t)
	state, _, err := j.allocateStagedRoot(context.Background(), pyTorchComponent, state, root)
	if err != nil {
		t.Fatal(err)
	}
	writePyTorchReady(t, root)
	effect := state.Effects["pytorch-engine"]
	effect.Phase, effect.Removing = Checked, true
	state.Effects["pytorch-engine"] = effect
	writePyTorchState(t, j, state)
	before, err := os.ReadFile(j.Path)
	if err != nil {
		t.Fatal(err)
	}
	r := NewRunner(j, nil)
	r.featureCheck = func() (FeatureStatus, error) { return FeatureStatus{Installed: true}, nil }
	old := pyTorchCLI
	pyTorchCLI = func(context.Context, ...string) error { t.Fatal("removing activation ran CLI"); return nil }
	t.Cleanup(func() { pyTorchCLI = old })
	if _, err := r.Advance(context.Background(), "pytorch-engine"); err == nil {
		t.Fatal("Checked activation discarded removal intent")
	}
	if _, err := j.Update(context.Background(), state.Plan.ID, "pytorch-engine", effect, Effect{Phase: Installed}); err == nil {
		t.Fatal("journal allowed removal-intent loss")
	}
	after, err := os.ReadFile(j.Path)
	if err != nil || string(before) != string(after) {
		t.Fatal("refused activation changed ownership", err)
	}
	if err := stagedRootMatches(effect, root); err != nil {
		t.Fatal("refused activation changed root", err)
	}
}

func TestPyTorchPackageModelApprovalAndOwnerRoster(t *testing.T) {
	plan := testOfferPlan("flux2-klein-4b-compact")
	offer, _ := catalogOffer(pyTorchPackage, kleinCompact)
	if plan.Engine != PyTorch || plan.ID == ApprovedBF16Plan().ID || len(plan.Assets) != len(offer.Files) {
		t.Fatal("model binding/tokenizer roster")
	}
	for i, asset := range plan.Assets {
		pin := offer.Files[i]
		if asset.Role != pin.Role || "sha256:"+asset.Download.SHA256 != pin.Artifact.Digest || asset.Download.Bytes != pin.Artifact.Size || asset.Download.URL != pin.Sources[0].Locator || !strings.Contains(asset.Download.URL, "/resolve/"+plan.Revision+"/") && i == 0 {
			t.Fatal("model pin drift", asset)
		}
	}
	c := choiceController(t, plan, nil, &choiceTransferFake{})
	c.StageModel = func(context.Context, string, string, map[string]string, func(int64, int64) error) error {
		t.Fatal("unapproved model effect")
		return nil
	}
	if _, err := c.Configure(context.Background(), false, nil); err == nil {
		t.Fatal("package replaced model approval")
	}
	if _, err := c.Start(context.Background(), approve(ApprovedBF16Plan())); err == nil {
		t.Fatal("wrong engine model consent")
	}
	if _, err := c.Start(context.Background(), approve(plan)); err != nil {
		t.Fatal(err)
	}
	c.Guard = func(context.Context) error { return errors.New("package changed") }
	if _, err := c.Configure(context.Background(), false, nil); err == nil {
		t.Fatal("stale package allowed model effect")
	}
	for _, target := range []struct{ os, arch string }{{"windows", "arm64"}, {"linux", "amd64"}, {"windows", "amd64"}} {
		catalog := catalogForTarget(target.os, target.arch)
		p, err := catalog.Plan([]AppID{PyTorch})
		if err != nil || p.Preparable || len(p.Blockers) == 0 {
			t.Fatalf("unbuilt native payload claimed: %+v %v", p, err)
		}
	}
}

func TestPyTorchReadinessRefusesChangedOrForeignState(t *testing.T) {
	for _, kind := range []string{"applied", "refused", "foreign", "disabled", "unowned", "staged", "checked", "resume", "missing", "missing-unowned"} {
		t.Run(kind, func(t *testing.T) {
			j, state, a, _, root := pyTorchFixture(t)
			state, _, err := j.allocateStagedRoot(context.Background(), pyTorchComponent, state, root)
			if err != nil {
				t.Fatal(err)
			}
			writePyTorchReady(t, root)
			e := state.Effects["pytorch-engine"]
			e.Phase = Installed
			if kind == "staged" {
				e.Phase = Staged
				path, _, _ := pyTorchRuntime().sandbox(root)
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "checked" {
				e.Phase = Checked
			}
			e.Removing = kind == "resume"
			state.Effects["pytorch-engine"] = e
			d, err := pyTorchDeclaration090At(a, []string{kleinCompact})
			if err != nil {
				t.Fatal(err)
			}
			state.EngineDeclarations = map[AppID]fwire.DeclarationWithExtensions{PyTorch: d}
			if kind == "unowned" || kind == "missing-unowned" || kind == "staged" || kind == "checked" {
				delete(state.EngineDeclarations, PyTorch)
			}
			writePyTorchState(t, j, state)
			if kind == "staged" || kind == "checked" {
				if _, _, _, err := ownedPyTorch(context.Background(), j); err == nil {
					t.Fatal("unfinished phase allowed model configuration")
				}
			}
			events := []string{}
			registry := &engineRegistryFake{declaration: &d, readiness: fwire.DeclarationReadinessIdle, withdrawOutcome: fwire.DeclarationEditOutcomeApplied, events: &events}
			if kind == "staged" || kind == "checked" {
				registry.declaration = nil
			}
			if kind == "refused" {
				registry.withdrawOutcome = fwire.DeclarationEditOutcomeConflict
			}
			if kind == "foreign" {
				copy := d
				copy.Declaration.Arguments = slices.Clone(d.Declaration.Arguments)
				copy.Declaration.Arguments = append(copy.Declaration.Arguments, "foreign")
				registry.declaration = &copy
			}
			if kind == "disabled" {
				registry.readiness = fwire.DeclarationReadinessDisabled
			}
			// The serve listing reads a deleted program as disabled/program:missing.
			if kind == "missing" || kind == "missing-unowned" {
				registry.readiness, registry.why = fwire.DeclarationReadinessDisabled, "program:missing"
			}
			oldRegistry := setupEngineRegistry
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
			t.Cleanup(func() { setupEngineRegistry = oldRegistry })
			ready, err := pyTorchReady(context.Background(), j, false)
			if err != nil {
				t.Fatal(err)
			}
			if ready != (kind == "applied" || kind == "refused") {
				t.Fatal("readiness adopted changed/foreign state", kind, ready)
			}
			if len(events) != 0 {
				t.Fatal("readiness effected a process", events)
			}
		})
	}
}

func TestPyTorchSameArtifactRetainsOwnershipAcrossOtherSetupChoices(t *testing.T) {
	j, state, _, _, root := pyTorchFixture(t)
	state, _, err := j.allocateStagedRoot(context.Background(), pyTorchComponent, state, root)
	if err != nil {
		t.Fatal(err)
	}
	e := state.Effects["pytorch-engine"]
	e.Phase = Installed
	state.Effects["pytorch-engine"] = e
	writePyTorchState(t, j, state)
	combined, err := j.Catalog().Plan([]AppID{PyTorch, SelectionEngine})
	if err != nil {
		t.Fatal(err)
	}
	next, err := j.SavePlan(context.Background(), combined)
	if err != nil || next.Effects["pytorch-engine"].ComponentRootKey != e.ComponentRootKey {
		t.Fatal("unrelated app setup lost/blocked ownership", err)
	}
	dropped, _ := j.Catalog().Plan([]AppID{SelectionEngine})
	if _, err := j.SavePlan(context.Background(), dropped); err == nil {
		t.Fatal("dropping native component lost removal proof")
	}
	changed := j.Catalog()
	for i := range changed.Components {
		if changed.Components[i].ID == "pytorch-engine" {
			copy := *changed.Components[i].Artifact
			copy.Version = "next-stack"
			changed.Components[i].Artifact = &copy
		}
	}
	j.catalogOverride = &changed
	replacement, err := changed.Plan([]AppID{PyTorch, SelectionEngine})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.SavePlan(context.Background(), replacement); err == nil {
		t.Fatal("native replacement discarded original component key")
	}
}

func TestPyTorchConfiguredModelRefusesWithdrawnRegistrationWithoutEffects(t *testing.T) {
	j, state, a, _, root := pyTorchFixture(t)
	state, _, err := j.allocateStagedRoot(context.Background(), pyTorchComponent, state, root)
	if err != nil {
		t.Fatal(err)
	}
	writePyTorchReady(t, root)
	e := state.Effects["pytorch-engine"]
	e.Phase = Installed
	state.Effects["pytorch-engine"] = e
	d, err := pyTorchDeclaration090At(a, []string{kleinCompact})
	if err != nil {
		t.Fatal(err)
	}
	state.EngineDeclarations = map[AppID]fwire.DeclarationWithExtensions{PyTorch: d}
	writePyTorchState(t, j, state)
	c, err := DefaultPyTorchController(j)
	if err != nil {
		t.Fatal(err)
	}
	model := ModelState{PlanID: c.plan().ID, Approved: true, ProviderConfigured: true, Effects: map[string]ModelEffect{}}
	for _, a := range c.plan().Assets {
		model.Effects[a.ID] = ModelEffect{Phase: Verified}
	}
	raw, _ := json.Marshal(model)
	if err := os.WriteFile(c.JournalPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	events := []string{}
	registry := &engineRegistryFake{readiness: fwire.DeclarationReadinessIdle, events: &events}
	oldRegistry, oldCLI := setupEngineRegistry, pyTorchCLI
	setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
	pyTorchCLI = func(context.Context, ...string) error {
		t.Fatal("withdrawn provider readiness replayed a CLI effect")
		return nil
	}
	t.Cleanup(func() { setupEngineRegistry, pyTorchCLI = oldRegistry, oldCLI })
	if status, err := c.Status(context.Background()); err != nil || status.Ready {
		t.Fatal("withdrawn registration remained Ready", err)
	}
	if _, err := c.Configure(context.Background(), false, nil); err == nil {
		t.Fatal("configured journal recreated withdrawn registration")
	}
	if registry.declares != 0 || len(events) != 0 {
		t.Fatal("status/configure effected registry", events)
	}
}

// The runtime input package is its own release component: once the plan
// that selects the engine is approved, the runner reserves its exact pinned
// download through the public job service, and never before.
func TestPyTorchInputPackageIsDownloadedOnlyAfterApproval(t *testing.T) {
	j, state, a, inputs, _ := pyTorchFixture(t)
	if err := os.RemoveAll(inputs); err != nil {
		t.Fatal(err)
	} // owned tiny fixture only
	state.Effects["pytorch-engine"] = Effect{Phase: Pending}
	state.ApprovedPlanID = ""
	writePyTorchState(t, j, state)
	transfer := &choiceTransferFake{}
	r := NewRunner(j, transfer)
	r.featureCheck = func() (FeatureStatus, error) { return FeatureStatus{Installed: true}, nil }
	if _, err := r.Advance(context.Background(), "pytorch-engine"); err == nil || len(transfer.reserved) != 0 {
		t.Fatal("an unapproved package reserved a download", transfer.reserved)
	}
	state.ApprovedPlanID = state.Plan.ID
	writePyTorchState(t, j, state)
	if _, err := r.Advance(context.Background(), "pytorch-engine"); err != nil {
		t.Fatal(err)
	}
	if len(transfer.reserved) != 1 || transfer.reserved[0].URL != a.URL || transfer.reserved[0].SHA256 != a.SHA256 || transfer.reserved[0].Bytes != a.Bytes {
		t.Fatalf("reserved %+v, want the pinned input package %s", transfer.reserved, a.URL)
	}
	current, err := j.Load(context.Background())
	if err != nil || current.Effects["pytorch-engine"].Phase != Requested || current.Effects["pytorch-engine"].Work == nil {
		t.Fatal("the download was not journaled as requested work", err)
	}
	if _, err := os.Stat(inputs); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("input staging installed before the download finished", err)
	}
}
