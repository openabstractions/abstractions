package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

func TestSettleTheNoiseKeepsProgramFilesAndOtherJournalFields(t *testing.T) {
	for _, phase := range []Phase{Pending, Requested, Verified, Installing, Uncertain, Staged, Checked, Failed, Installed, Removed} {
		t.Run(string(phase), func(t *testing.T) {
			shortTheNoiseHome(t)
			ctx := t.Context()
			const id = "thenoise-engine"
			catalog := fixtureCatalog()
			pin := checkedEngineArtifact()
			for i := range catalog.Components {
				if catalog.Components[i].ID == id {
					catalog.Components[i].Artifact = &pin
					catalog.Components[i].Pending = ""
				}
			}
			journal := Journal{Path: filepath.Join(t.TempDir(), "plan.json"), catalogOverride: &catalog}
			plan := mustPlanOf(t, catalog, TheNoise)
			state, err := journal.SavePlan(ctx, plan)
			if err != nil {
				t.Fatal(err)
			}
			root, err := installPath(pin)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(root, "e"), 0o700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(root, "e", "fixture.txt")
			if err := os.WriteFile(file, []byte("keep this"), 0o600); err != nil {
				t.Fatal(err)
			}
			prior := Effect{Phase: phase, Removing: true, Revision: 5, Reason: "earlier removal",
				StagedPath: "existing download", Work: &WorkIdentity{Key: "fixture request"},
				Retired: []Artifact{{Version: "earlier kept entry"}}}
			state.Effects[id] = prior
			raw, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(journal.Path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			status, err := NewRunner(journal, nil).SettleRemoval(ctx, id)
			after, readErr := journal.Load(ctx)
			prior.Phase, prior.Removing, prior.Revision, prior.Reason = Failed, false, 6, checkedSettledReason
			state.Effects[id] = prior
			note := "TheNoise's removal stopped. Any remaining files were kept in " + root + ". TheNoise isn't ready."
			if err != nil || readErr != nil || status.Ready || !reflect.DeepEqual(after, state) ||
				len(status.Components) != 1 || !slices.Equal(status.Components[0].KeptFiles, []string{note}) {
				t.Fatalf("settlement changed custody or reported readiness: %+v, %v, %v", status, err, readErr)
			}
			if got, err := os.ReadFile(file); err != nil || string(got) != "keep this" {
				t.Fatalf("settlement changed the kept files: %q, %v", got, err)
			}
		})
	}
}

func TestOlderSettledTheNoiseInstallationNeedsCheck(t *testing.T) {
	shortTheNoiseHome(t)
	ctx := t.Context()
	const id = "thenoise-engine"
	catalog := fixtureCatalog()
	pin := checkedEngineArtifact()
	for i := range catalog.Components {
		if catalog.Components[i].ID == id {
			catalog.Components[i].Artifact = &pin
			catalog.Components[i].Pending = ""
		}
	}
	journal := Journal{Path: filepath.Join(t.TempDir(), "plan.json"), catalogOverride: &catalog}
	state, err := journal.SavePlan(ctx, mustPlanOf(t, catalog, TheNoise))
	if err != nil {
		t.Fatal(err)
	}
	for _, requirement := range state.Plan.Configuration {
		state.Configuration[requirement.ID] = true
	}
	state.Effects[id] = Effect{Phase: Installed, Reason: "ordinary installation", Revision: 7}
	if !state.Ready() {
		t.Fatal("the ordinary installed state did not satisfy Setup")
	}
	effect := state.Effects[id]
	effect.Reason = checkedOlderSettledReason
	state.Effects[id] = effect
	if state.Ready() {
		t.Fatal("the older settled mark satisfied Setup")
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal.Path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ownedTheNoise(ctx, journal); err == nil {
		t.Fatal("the older settled mark established engine ownership")
	}
	if ready, err := theNoiseReady(ctx, journal); err != nil || ready {
		t.Fatalf("the older settled mark reported readiness: %t, %v", ready, err)
	}
	status := NewRunner(journal, nil).status(ctx, state)
	if status.Ready || len(status.Components) != 1 || status.Components[0].Effect.Phase != Failed ||
		status.Components[0].Effect.Reason != "TheNoise's removal stopped. TheNoise isn't ready." || len(status.Components[0].KeptFiles) != 0 {
		t.Fatalf("the older settled mark was displayed incorrectly: %+v", status)
	}
	after, err := journal.Load(ctx)
	if err != nil || !reflect.DeepEqual(after, state) {
		t.Fatalf("the read checks changed the older mark: %+v, %v", after, err)
	}
}

func TestTheNoiseOffStepsPreservePausedPlanAndKeepIndependentWork(t *testing.T) {
	shortTheNoiseHome(t)
	ctx := t.Context()
	const id = "thenoise-engine"
	catalog := withTheNoisePin(fixtureCatalog())
	journal := Journal{Path: filepath.Join(t.TempDir(), "plan.json"), catalogOverride: &catalog}
	plan := mustPlanOf(t, catalog, fixtureApp, TheNoise)
	transfer := &fakeTransfer{}
	runner := NewRunner(journal, transfer)
	runner.featureCheck = func() (FeatureStatus, error) {
		t.Fatal("an off TheNoise action reached the package feature")
		return FeatureStatus{}, nil
	}
	runner.healthCheck = func(context.Context, string, Artifact, string) error {
		t.Fatal("an off TheNoise action reached the health check")
		return nil
	}
	if _, err := runner.Start(ctx, plan.Selected); err == nil {
		t.Fatal("TheNoise began a first installation")
	}
	if _, err := os.Stat(journal.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused first install wrote its plan: %v", err)
	}
	state, err := journal.SavePlan(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	pin := checkedEngineArtifact()
	root, err := installPath(pin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "fixture.txt")
	if err := os.WriteFile(file, []byte("keep this"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("One Install carries a failed row from the approved plan", func(t *testing.T) {
		carryJournal := journal
		carryJournal.Path = filepath.Join(t.TempDir(), "plan.json")
		previous, err := carryJournal.SavePlan(ctx, mustPlanOf(t, catalog, TheNoise))
		if err != nil {
			t.Fatal(err)
		}
		kept := Effect{Phase: Failed, Revision: 7, Reason: checkedSettledReason,
			StagedPath: "paused download", Retired: []Artifact{pin}, Work: &WorkIdentity{Key: "kept request"}}
		previous.Effects[id] = kept
		declaration, err := expectedTheNoiseDeclaration(root)
		if err != nil {
			t.Fatal(err)
		}
		previous.EngineDeclarations = map[AppID]fwire.DeclarationWithExtensions{TheNoise: declaration}
		saveDroppedRetiredFixture(t, carryJournal, previous)
		carryTransfer := &fakeTransfer{}
		carryRunner := NewRunner(carryJournal, carryTransfer)
		feature := FeatureStatus{Installed: true}
		offer, err := carryRunner.StepEngineOffer(ctx, feature, fixtureApp)
		if err != nil || offer.Reason != "" || !slices.Contains(offer.Packages, TheNoise) {
			t.Fatalf("the independent offer did not carry the existing choice: %+v, %v", offer, err)
		}
		if _, err := carryRunner.Start(ctx, offer.Packages); err == nil {
			t.Fatal("an explicit mixed plan began the unproved TheNoise action")
		}
		// A later effect under this same plan can't pass a stale carry check.
		changed := previous
		changed.Effects = map[string]Effect{id: kept}
		kept.Revision++
		changed.Effects[id] = kept
		saveDroppedRetiredFixture(t, carryJournal, changed)
		if _, err := carryJournal.savePlan(ctx, plan, &previous); err == nil {
			t.Fatal("the plan save accepted a stale carried effect")
		}
		read := func() (FeatureStatus, error) { return feature, nil }
		add := func(context.Context) (FeatureStatus, error) {
			t.Fatal("independent engine already has its feature")
			return FeatureStatus{}, nil
		}
		if _, err := carryRunner.StepEngine(ctx, offer, read, add); err != nil {
			t.Fatal(err)
		}
		after, err := carryJournal.Load(ctx)
		if err != nil || after.Ready() || after.Plan.ID != offer.PlanID || after.Effects[fixtureComponent].Phase != Requested ||
			!reflect.DeepEqual(after.Effects[id], kept) || !reflect.DeepEqual(after.EngineDeclarations, changed.EngineDeclarations) ||
			carryTransfer.reserve != 1 || carryTransfer.submit != 1 {
			t.Fatalf("independent work didn't preserve the failed effect: %+v, %v", after, err)
		}
		if data, err := os.ReadFile(file); err != nil || string(data) != "keep this" {
			t.Fatalf("carrying the record changed the kept files: %q, %v", data, err)
		}
	})
	for _, effect := range []Effect{
		{Phase: Pending}, {Phase: Requested, Work: &WorkIdentity{Key: "paused"}}, {Phase: Verified},
		{Phase: Installing}, {Phase: Staged}, {Phase: Checked}, {Phase: Uncertain},
		{Phase: Failed, Retired: []Artifact{pin}}, {Phase: Failed, Reason: checkedSettledReason},
		{Phase: Installed, Reason: checkedOlderSettledReason}, {Phase: Installed, Removing: true},
	} {
		t.Run(string(effect.Phase)+effect.Reason, func(t *testing.T) {
			state.Effects[id] = effect
			before, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(journal.Path, before, 0o600); err != nil {
				t.Fatal(err)
			}
			actions := []func() (Status, error){
				func() (Status, error) { return runner.Advance(ctx, id) },
				func() (Status, error) { return runner.Retry(ctx, id) },
				func() (Status, error) { return runner.checkHealth(ctx, state, id, pin, effect) },
				func() (Status, error) { return runner.activate(ctx, state, id, pin, effect) },
			}
			for _, action := range actions {
				status, err := action()
				if err == nil || status.Ready || status.NextAutomatic() != fixtureComponent {
					t.Fatalf("a paused action ran or stopped the independent package: %+v, %v", status, err)
				}
			}
			after, err := os.ReadFile(journal.Path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("a paused action changed the journal: %v", err)
			}
			if data, err := os.ReadFile(file); err != nil || string(data) != "keep this" {
				t.Fatalf("a paused action changed the kept files: %q, %v", data, err)
			}
			if transfer.reserve+transfer.submit+transfer.observe != 0 {
				t.Fatalf("a paused action advanced a transfer: %+v", transfer)
			}
		})
	}
	if _, err := runner.AdvanceAutomatic(ctx); err != nil || transfer.reserve != 1 || transfer.submit != 1 {
		t.Fatalf("independent automatic work did not advance: %+v, %v", transfer, err)
	}
}

func TestTheNoiseStepRequiresItsCurrentPackageReceipt(t *testing.T) {
	ctx := t.Context()
	journal, root, declaration := ownedTheNoiseFixture(t)
	registry := &theNoiseRegistryFake{declaration: &declaration, readiness: fwire.DeclarationReadinessIdle}
	priorRegistry := setupEngineRegistry
	setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
	t.Cleanup(func() { setupEngineRegistry = priorRegistry })
	runner := NewRunner(journal, &fakeTransfer{})
	feature := FeatureStatus{Installed: true}
	offer, err := runner.StepEngineOffer(ctx, feature, TheNoise)
	if err != nil || offer.Reason != "" || !offer.EngineReady {
		t.Fatalf("the exact ordinary installation was refused: %+v, %v", offer, err)
	}
	read := func() (FeatureStatus, error) { return feature, nil }
	add := func(context.Context) (FeatureStatus, error) {
		t.Fatal("the ordinary installation already had its feature")
		return FeatureStatus{}, nil
	}
	if done, err := runner.StepEngine(ctx, offer, read, add); err != nil || !done {
		t.Fatalf("the exact ordinary installation did not complete: %t, %v", done, err)
	}
	if err := os.WriteFile(filepath.Join(root, "e", "engine.bat"), []byte("different inert fixture bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused, err := runner.StepEngineOffer(ctx, feature, TheNoise)
	if err != nil || refused.Reason == "" || refused.EngineReady {
		t.Fatalf("the changed package stayed offered as ready: %+v, %v", refused, err)
	}
	if done, err := runner.StepEngine(ctx, offer, func() (FeatureStatus, error) {
		t.Fatal("the changed package reached the feature")
		return FeatureStatus{}, nil
	}, add); err == nil || done || registry.declares != 0 {
		t.Fatalf("the changed package with its exact old row completed: %t, %v", done, err)
	}
}

func TestTheNoiseStepChecksTheApprovedTargetAfterFeatureRead(t *testing.T) {
	for _, change := range []string{"different plan", "changed effect", "missing registration", "plan changed during registration read"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			journal, _, declaration := ownedTheNoiseFixture(t)
			catalog := withTheNoisePin(fixtureCatalog())
			journal.catalogOverride = &catalog
			before, err := journal.SavePlan(ctx, mustPlanOf(t, catalog, TheNoise))
			if err != nil {
				t.Fatal(err)
			}
			registry := &theNoiseRegistryFake{declaration: &declaration, readiness: fwire.DeclarationReadinessIdle}
			priorRegistry := setupEngineRegistry
			read := false
			planChanged := false
			setupEngineRegistry = func(context.Context) (engineRegistry, error) {
				if read && change == "plan changed during registration read" {
					if _, err := journal.SavePlan(ctx, mustPlanOf(t, catalog, fixtureApp)); err != nil {
						t.Fatal(err)
					}
					planChanged = true
				}
				return registry, nil
			}
			t.Cleanup(func() { setupEngineRegistry = priorRegistry })
			transfer := &fakeTransfer{}
			runner := NewRunner(journal, transfer)
			feature := FeatureStatus{Installed: true}
			offer, err := runner.StepEngineOffer(ctx, feature, TheNoise)
			if err != nil || offer.Reason != "" || !offer.EngineReady {
				t.Fatalf("the original target was not offered: %+v, %v", offer, err)
			}
			done, err := runner.StepEngine(ctx, offer, func() (FeatureStatus, error) {
				read = true
				switch change {
				case "different plan":
					_, err := journal.SavePlan(ctx, mustPlanOf(t, catalog, fixtureApp))
					if err != nil {
						t.Fatal(err)
					}
				case "changed effect":
					const id = "thenoise-engine"
					_, err := journal.Update(ctx, offer.PlanID, id, before.Effects[id], Effect{Phase: Verified, StagedPath: "existing verified stage"})
					if err != nil {
						t.Fatal(err)
					}
				case "missing registration":
					registry.declaration = nil
				}
				return feature, nil
			}, func(context.Context) (FeatureStatus, error) {
				t.Fatal("the feature read already showed the adapter installed")
				return FeatureStatus{}, nil
			})
			if !read || change == "plan changed during registration read" && !planChanged ||
				done || err == nil || transfer.reserve+transfer.submit != 0 || registry.declares != 0 {
				t.Fatalf("a changed target completed or advanced work: read=%t done=%t, %v", read, done, err)
			}
		})
	}
}

// Owner, 2026-12-05 (question 73): native-archive folders get no Remove and
// their files stay. A removal mark an earlier release saved settles without
// deleting anything: intact files are installed, changed files stay
// installed, a folder the removal moved aside stays where it is and the
// package is Failed for Try again, and an uncertain one stays uncertain.
func TestSettleRemovalDropsASavedMarkAndKeepsFiles(t *testing.T) {
	ctx := context.Background()
	r, _, root := installedFixture(t)
	const component = "lemonade-engine"
	effect := func() Effect {
		t.Helper()
		state, err := r.Journal.Load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return state.Effects[component]
	}
	setEffect := func(e Effect) {
		t.Helper()
		state, err := r.Journal.Load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		state.Effects[component] = e
		raw, _ := json.Marshal(state)
		if err := os.WriteFile(r.Journal.Path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	settle := func(want Phase) {
		t.Helper()
		if _, err := r.SettleRemoval(ctx, component); err != nil {
			t.Fatal(err)
		}
		if e := effect(); e.Removing || e.Phase != want {
			t.Fatalf("settled effect %+v, want %s", e, want)
		}
	}
	var member string
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && member == "" {
			member = path
		}
		return err
	}); err != nil || member == "" {
		t.Fatalf("no installed file: %v", err)
	}

	setEffect(Effect{Phase: Installed, Removing: true, Revision: 2})
	settle(Installed)
	if _, err := os.Stat(member); err != nil {
		t.Fatal("settling deleted the installation")
	}
	again := effect()
	settle(Installed)
	if effect().Revision != again.Revision {
		t.Fatal("settling a settled component changed it")
	}
	setEffect(Effect{Phase: Uncertain, Removing: true, Revision: 8, ResourceIndex: 1})
	settle(Installed)

	personal := filepath.Join(root, "personal.txt")
	if err := os.WriteFile(personal, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(member, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	setEffect(Effect{Phase: Installed, Removing: true, Revision: 10})
	settle(Installed)
	setEffect(Effect{Phase: Uncertain, Removing: true, Revision: 12})
	settle(Uncertain)

	aside := filepath.Join(filepath.Dir(root), "."+filepath.Base(root)+".removing")
	if err := os.Rename(root, aside); err != nil {
		t.Fatal(err)
	}
	setEffect(Effect{Phase: Installed, Removing: true, Revision: 14})
	settle(Failed)
	if raw, err := os.ReadFile(filepath.Join(aside, "personal.txt")); err != nil || string(raw) != "kept" {
		t.Fatalf("the moved folder did not stay: %q, %v", raw, err)
	}
}
