package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

func shortTheNoiseHome(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp(shortTheNoiseTempRoot(), "tn-")
	if err != nil {
		t.Fatal(err)
	}
	created := root
	t.Cleanup(func() { _ = os.RemoveAll(created) })
	root = shortTheNoiseFixturePath(t, root)
	previous := chosenHome.Load()
	chosenHome.Store(&homeChoice{home: Home{Config: filepath.Join(root, "c"), Data: root}})
	t.Cleanup(func() { chosenHome.Store(previous) })
	return root
}

func TestTheNoiseArchiveReceiptIsOutsideExactEngineChild(t *testing.T) {
	root := shortTheNoiseHome(t)
	zipPath, pin := archiveFixture(t, archiveEntry{name: "./"}, archiveEntry{name: "./engine.bat", data: "fixture"}, archiveEntry{name: "./bin/library.dll", data: "fixture"})
	pin.InstallIdentity = "tn"
	destination := filepath.Join(root, "r")
	if err := InstallArchive(context.Background(), pin, zipPath, destination); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(destination, archiveMarker)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(destination, "e", archiveMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker reached engine: %v", err)
	}
	if _, err := os.Stat(filepath.Join(destination, "e", "engine.bat")); err != nil {
		t.Fatal(err)
	}
	if ok, err := ArchiveInstalled(pin, destination); err != nil || !ok {
		t.Fatalf("outer receipt: %t %v", ok, err)
	}
	if err := InstallArchive(context.Background(), pin, zipPath, destination); err == nil {
		t.Fatal("existing tree overwritten")
	}
}

func TestTheNoiseArchiveChecksStageAndFinalRootLimit(t *testing.T) {
	root := shortTheNoiseHome(t)
	zipPath, pin := archiveFixture(t, archiveEntry{name: "./engine.bat", data: "fixture"})
	pin.InstallIdentity = "tn"
	// The final name fits, but the unique same-parent staging name does not.
	parent := filepath.Join(root, strings.Repeat("p", 78-len(root)-1))
	destination := filepath.Join(parent, "r")
	if err := shortBatchFolder(filepath.Join(destination, "e")); err != nil {
		t.Fatal(err)
	}
	if err := InstallArchive(context.Background(), pin, zipPath, destination); err == nil {
		t.Fatal("overlong staged engine accepted")
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published after stage refusal: %v", err)
	}
	if err := shortBatchFolder(filepath.Join(root, strings.Repeat("p", 88))); err == nil {
		t.Fatal("overlong final engine accepted")
	}
}

func TestTheNoiseModelApprovalAndGuardAreSeparate(t *testing.T) {
	plan := TheNoiseModelPlan()
	if plan.Engine != TheNoise || plan.ID == ApprovedBF16Plan().ID || len(plan.Assets) != 3 {
		t.Fatalf("unbound model plan: %+v", plan)
	}
	transfer := &choiceTransferFake{}
	c := choiceController(t, plan, nil, transfer)
	c.StageModel = func(context.Context, string, string, map[string]string, func(int64, int64) error) error {
		t.Fatal("unapproved configuration ran")
		return nil
	}
	if _, err := c.Configure(context.Background(), false, nil); err == nil {
		t.Fatal("package approval substituted for model consent")
	}
	if _, err := c.Start(context.Background(), approve(ApprovedBF16Plan())); err == nil {
		t.Fatal("Lemonade approval accepted for TheNoise")
	}
	if _, err := c.Start(context.Background(), approve(plan)); err != nil {
		t.Fatal(err)
	}
	c.Guard = func(context.Context) error { return errors.New("owned engine no longer approved") }
	for _, operation := range []func() error{
		func() error { _, err := c.Advance(context.Background(), "main"); return err },
		func() error { _, err := c.Retry(context.Background(), "main"); return err },
		func() error { _, err := c.Configure(context.Background(), false, nil); return err },
	} {
		if err := operation(); err == nil {
			t.Fatal("changed engine approval accepted")
		}
	}
	if len(transfer.reserved) != 0 {
		t.Fatal("denied action reserved a transfer")
	}
}

type theNoiseRegistryFake struct {
	declaration     *fwire.DeclarationWithExtensions
	readiness       fwire.DeclarationReadiness
	why             string
	declaredBy      string
	accepted        []string
	pictureStore    *fwire.DeclarationStateV2
	withdrawOutcome fwire.DeclarationEditOutcome
	declareOutcome  fwire.DeclarationEditOutcome
	declareError    error
	declares        int
	events          *[]string
}

func (r *theNoiseRegistryFake) Declarations(context.Context) (fwire.DeclarationListV2, error) {
	page := fwire.DeclarationListV2{Outcome: fwire.DeclarationListOutcomePage, Revision: "revision"}
	if r.declaration != nil {
		page.Declarations = []fwire.DeclarationStateV2{{State: fwire.DeclarationState{Declaration: r.declaration.Declaration, Readiness: r.readiness, Why: r.why, DeclaredBy: r.declaredBy, Accepted: r.accepted}, SupportedExtensions: r.declaration.SupportedExtensions}}
	}
	if r.pictureStore != nil {
		page.Declarations = append(page.Declarations, *r.pictureStore)
	}
	return wirePage(page)
}

// wirePage is page as Setup reads it from the runtime: encoded and decoded
// by the registry codec, which drops empty optional lists.
func wirePage(page fwire.DeclarationListV2) (fwire.DeclarationListV2, error) {
	if page.Declarations == nil {
		page.Declarations = []fwire.DeclarationStateV2{}
	}
	for i := range page.Declarations {
		if page.Declarations[i].State.Readiness == 0 {
			page.Declarations[i].State.Readiness = fwire.DeclarationReadinessIdle
		}
		if page.Declarations[i].State.Described == nil {
			page.Declarations[i].State.Described = []fwire.ServiceState{}
		}
	}
	decoded, err := fwire.DecodeDeclarationListV2(fwire.EncodeDeclarationListV2(&page))
	if err != nil {
		return fwire.DeclarationListV2{}, err
	}
	return *decoded, nil
}
func (r *theNoiseRegistryFake) Declare(_ context.Context, _ string, d fwire.DeclarationWithExtensions) (fwire.DeclarationChange, error) {
	r.declares++
	r.declaration = &d
	return fwire.DeclarationChange{Outcome: r.declareOutcome}, r.declareError
}

func TestTheNoiseReadinessTracksCurrentRegistryWithoutEffects(t *testing.T) {
	j, _, d := ownedTheNoiseFixture(t)
	c, err := DefaultTheNoiseController(j)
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
	r := &theNoiseRegistryFake{declaration: &d, readiness: fwire.DeclarationReadinessIdle, events: &events}
	oldRegistry, oldCLI := setupEngineRegistry, theNoiseCLI
	setupEngineRegistry = func(context.Context) (engineRegistry, error) { return r, nil }
	theNoiseCLI = func(context.Context, ...string) error { t.Fatal("readiness/configuration ran CLI"); return nil }
	t.Cleanup(func() { setupEngineRegistry, theNoiseCLI = oldRegistry, oldCLI })
	if status, err := c.Status(context.Background()); err != nil || !status.Ready {
		t.Fatalf("owned idle registration: %+v %v", status, err)
	}
	for _, kind := range []string{"absent", "disabled", "foreign"} {
		copy := d
		copy.Declaration.Arguments = slices.Clone(d.Declaration.Arguments)
		r.declaration = &copy
		r.readiness = fwire.DeclarationReadinessIdle
		switch kind {
		case "absent":
			r.declaration = nil
		case "disabled":
			r.readiness = fwire.DeclarationReadinessDisabled
		case "foreign":
			copy.Declaration.Arguments = append(copy.Declaration.Arguments, "foreign")
		}
		if status, err := c.Status(context.Background()); err != nil || status.Ready {
			t.Fatalf("%s stayed ready: %+v %v", kind, status, err)
		}
		if _, err := c.Configure(context.Background(), false, nil); err == nil {
			t.Fatalf("%s configuration silently accepted", kind)
		}
	}
	if r.declares != 0 || len(events) != 0 {
		t.Fatal("registry readiness changed registration")
	}
}

func TestTheNoiseUnprovedConfigureKeepsBothJournals(t *testing.T) {
	ctx := t.Context()
	journal, _, declaration := ownedTheNoiseFixture(t)
	controller, err := DefaultTheNoiseController(journal)
	if err != nil {
		t.Fatal(err)
	}
	packageBefore, err := os.ReadFile(journal.Path)
	if err != nil {
		t.Fatal(err)
	}
	registry := &theNoiseRegistryFake{}
	oldRegistry := setupEngineRegistry
	setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }
	t.Cleanup(func() { setupEngineRegistry = oldRegistry })
	for _, configuring := range []bool{false, true} {
		model := ModelState{PlanID: controller.plan().ID, Approved: true, ProviderConfiguring: configuring, Effects: map[string]ModelEffect{}}
		for _, asset := range controller.plan().Assets {
			model.Effects[asset.ID] = ModelEffect{Phase: Verified, StagedPath: asset.digestStagePath(controller.StageDir)}
		}
		modelBefore, err := json.Marshal(model)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(controller.JournalPath, modelBefore, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, action := range []func() (ModelStatus, error){
			func() (ModelStatus, error) { return controller.Configure(ctx, false, nil) },
			func() (ModelStatus, error) { return controller.ReconcileProvider(ctx) },
		} {
			status, err := action()
			if err == nil || status.Ready || status.ProviderConfigured {
				t.Fatalf("unproved registration configured a model: %+v, %v", status, err)
			}
			for path, before := range map[string][]byte{journal.Path: packageBefore, controller.JournalPath: modelBefore} {
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("a refused action changed a journal: %v", err)
				}
			}
		}
	}
	registry.declaration, registry.readiness = &declaration, fwire.DeclarationReadinessIdle
	if _, err := (NewRunner(journal, nil)).Advance(ctx, "thenoise-engine"); err != nil || registry.declares != 0 {
		t.Fatalf("the exact ordinary registration wasn't preserved: %v, %d declares", err, registry.declares)
	}
}

func TestTheNoiseConfirmedRegistrationRefusalCannotClaimIdenticalForeignRow(t *testing.T) {
	for _, reply := range []string{"confirmed-conflict", "lost-reply", "unavailable-after-effect"} {
		t.Run(reply, func(t *testing.T) {
			lostReply := reply != "confirmed-conflict"
			j, _, d := ownedTheNoiseFixture(t)
			state, _ := j.Load(context.Background())
			delete(state.EngineDeclarations, TheNoise)
			raw, _ := json.Marshal(state)
			if err := os.WriteFile(j.Path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			events := []string{}
			r := &theNoiseRegistryFake{declareOutcome: fwire.DeclarationEditOutcomeConflict, events: &events}
			if reply == "lost-reply" {
				r.declareError = errors.New("reply lost after effect")
			}
			if reply == "unavailable-after-effect" {
				r.declareOutcome = fwire.DeclarationEditOutcomeUnavailable
			}
			oldRegistry, oldCLI := setupEngineRegistry, theNoiseCLI
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return r, nil }
			theNoiseCLI = func(context.Context, ...string) error { t.Fatal("foreign registration permitted unlock"); return nil }
			t.Cleanup(func() { setupEngineRegistry, theNoiseCLI = oldRegistry, oldCLI })
			if err := registerSetupEngine(context.Background(), j, state, engineUpkeep{engine: TheNoise, title: checkedEngineTitle, next: d}); err == nil {
				t.Fatal("refused registration accepted")
			}
			state, _ = j.Load(context.Background())
			_, intent := state.EngineDeclarations[TheNoise]
			if intent != lostReply {
				t.Fatalf("declaration intent after reply: %t lost=%t", intent, lostReply)
			}
			err := registerSetupEngine(context.Background(), j, state, engineUpkeep{engine: TheNoise, title: checkedEngineTitle, next: d})
			if lostReply {
				if err != nil {
					t.Fatalf("exact lost-reply recovery: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("confirmed conflict's foreign exact row claimed on retry")
			}
			if len(events) != 0 {
				t.Fatalf("foreign row withdrawn: %v", events)
			}
		})
	}
}
func (r *theNoiseRegistryFake) ReplacePinned(_ context.Context, _ string, d fwire.PinnedDeclaration) (fwire.DeclarationChange, error) {
	*r.events = append(*r.events, "replace")
	if r.declaration == nil {
		return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeConflict, Reason: "name"}, nil
	}
	r.declaration = &fwire.DeclarationWithExtensions{Declaration: d.Declaration, SupportedExtensions: d.SupportedExtensions}
	return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeApplied}, nil
}
func (r *theNoiseRegistryFake) Withdraw(context.Context, string, string) (fwire.DeclarationChange, error) {
	*r.events = append(*r.events, "withdraw/halt")
	if r.withdrawOutcome == fwire.DeclarationEditOutcomeApplied {
		r.declaration = nil
	}
	return fwire.DeclarationChange{Outcome: r.withdrawOutcome}, nil
}

// The fixture synthesizes only a tiny receipt/tree and journal; it invokes no
// installed adapter, native engine, MSI or security probe.
func ownedTheNoiseFixture(t *testing.T) (Journal, string, fwire.DeclarationWithExtensions) {
	shortTheNoiseHome(t)
	ctx := context.Background()
	j, err := DefaultJournal()
	if err != nil {
		t.Fatal(err)
	}
	// The catalogue pinned TheNoise for Windows x64 only until it stopped
	// shipping (withTheNoisePin); the ownership and readiness rules these
	// tests check read the journal's catalogue and are the same on every
	// platform.
	windows := withTheNoisePin(catalogForTarget("windows", "amd64"))
	j.catalogOverride = &windows
	plan, err := j.Catalog().Plan([]AppID{TheNoise})
	if err != nil {
		t.Fatal(err)
	}
	state, err := j.SavePlan(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	root, providerState, models, err := theNoiseFolders()
	if err != nil {
		t.Fatal(err)
	}
	zipPath, pin := archiveFixture(t, archiveEntry{name: "./engine.bat", data: "fixture"})
	pin.InstallIdentity = "tn"
	if err := InstallArchive(ctx, pin, zipPath, root); err != nil {
		t.Fatal(err)
	}
	// This removal-order fixture substitutes only its actual tiny ZIP's
	// source observation. The ordinary source owner still verifies that ZIP's
	// exact pin and roster. It supplies no upstream archive qualification.
	oldRoster := receiptArchiveRoster
	fixtureSource := ""
	receiptArchiveRoster = func(ctx context.Context, a Artifact, source string) ([]archiveFileRecord, []string, error) {
		if source == fixtureSource && a.SHA256 == checkedEngineArtifact().SHA256 {
			return expectedArchiveRoster(ctx, pin, source)
		}
		return oldRoster(ctx, a, source)
	}
	t.Cleanup(func() { receiptArchiveRoster = oldRoster })
	raw, err := os.ReadFile(filepath.Join(root, archiveMarker))
	if err != nil {
		t.Fatal(err)
	}
	var receipt archiveReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		t.Fatal(err)
	}
	fixtureSource = receipt.ArchivePath
	a := checkedEngineArtifact()
	receipt.ArtifactSHA256, receipt.Version = a.SHA256, a.Version
	raw, _ = json.Marshal(receipt)
	if err := os.WriteFile(filepath.Join(root, archiveMarker), raw, 0600); err != nil {
		t.Fatal(err)
	}
	d, err := expectedTheNoiseDeclaration(root)
	if err != nil {
		t.Fatal(err)
	}
	state.Effects["thenoise-engine"] = Effect{Phase: Installed, Revision: 1}
	state.EngineDeclarations = map[AppID]fwire.DeclarationWithExtensions{TheNoise: d}
	raw, _ = json.Marshal(state)
	if err := os.WriteFile(j.Path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(providerState, "audit.jsonl"), filepath.Join(providerState, "content", "personal.png"), filepath.Join(models, "personal.safetensors"), filepath.Join(providerState, theNoiseEngineFolder+".manifest"), filepath.Join(providerState, theNoiseEngineFolder+".files")} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("personal"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return j, root, d
}

func TestTheNoiseDeclarationIdentityPreservesArgumentsAndSamePlanOwnership(t *testing.T) {
	j, root, d := ownedTheNoiseFixture(t)
	actual := d
	actual.Declaration.Arguments = slices.Clone(d.Declaration.Arguments)
	// A harmless existing-file hard-link alias resolves through identity.SameFile.
	program := filepath.Join(filepath.Dir(root), "adapter.fixture")
	alias := program + ".alias"
	if err := os.WriteFile(program, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(program, alias); err != nil {
		t.Fatal(err)
	}
	d.Declaration.Program, actual.Declaration.Program = program, alias
	before := slices.Clone(actual.Declaration.Arguments)
	if !sameEngineDeclaration(actual, d) {
		t.Fatal("same-file alias refused")
	}
	if !reflect.DeepEqual(before, actual.Declaration.Arguments) {
		t.Fatal("comparison modified registry arguments")
	}
	state, _ := j.Load(context.Background())
	state, err := j.SavePlan(context.Background(), state.Plan)
	if err != nil || len(state.EngineDeclarations) != 1 {
		t.Fatalf("same plan lost declaration ownership: %+v %v", state, err)
	}
}

// A row the runtime disabled because its program is missing is a leftover of a
// deleted program: Setup withdraws it and declares afresh. A row the person
// turned off stays theirs.
func TestSetupWithdrawsDeclarationWhoseProgramIsMissing(t *testing.T) {
	for _, why := range []string{"program:missing", ""} {
		t.Run("why="+why, func(t *testing.T) {
			j, _, d := ownedTheNoiseFixture(t)
			state, _ := j.Load(context.Background())
			delete(state.EngineDeclarations, TheNoise)
			raw, _ := json.Marshal(state)
			if err := os.WriteFile(j.Path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			stale := d
			stale.Declaration.Program = filepath.Join(t.TempDir(), "gone", "thenoise.exe")
			events := []string{}
			r := &theNoiseRegistryFake{declaration: &stale, readiness: fwire.DeclarationReadinessDisabled, why: why, withdrawOutcome: fwire.DeclarationEditOutcomeApplied, declareOutcome: fwire.DeclarationEditOutcomeApplied, events: &events}
			oldRegistry := setupEngineRegistry
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return r, nil }
			t.Cleanup(func() { setupEngineRegistry = oldRegistry })
			err := registerSetupEngine(context.Background(), j, state, engineUpkeep{engine: TheNoise, title: checkedEngineTitle, next: d})
			if why == "" {
				if err == nil || len(events) != 0 || r.declares != 0 {
					t.Fatalf("person-disabled row changed: %v %v %d", err, events, r.declares)
				}
				return
			}
			if err != nil || len(events) != 1 || r.declares != 1 || r.declaration == nil || !sameEngineDeclaration(*r.declaration, d) {
				t.Fatalf("missing-program row not replaced: %v %v %d", err, events, r.declares)
			}
		})
	}
}

// A product's declaration whose program is missing stays the product's:
// Setup withdraws nothing and reports the name as owned elsewhere.
func TestSetupKeepsProductDeclarationWhoseProgramIsMissing(t *testing.T) {
	j, _, d := ownedTheNoiseFixture(t)
	state, _ := j.Load(context.Background())
	delete(state.EngineDeclarations, TheNoise)
	stale := d
	stale.Declaration.Program = filepath.Join(t.TempDir(), "gone", "thenoise.exe")
	events := []string{}
	r := &theNoiseRegistryFake{declaration: &stale, readiness: fwire.DeclarationReadinessDisabled, why: "program:missing", declaredBy: "product", withdrawOutcome: fwire.DeclarationEditOutcomeApplied, declareOutcome: fwire.DeclarationEditOutcomeApplied, events: &events}
	oldRegistry := setupEngineRegistry
	setupEngineRegistry = func(context.Context) (engineRegistry, error) { return r, nil }
	t.Cleanup(func() { setupEngineRegistry = oldRegistry })
	err := registerSetupEngine(context.Background(), j, state, engineUpkeep{engine: TheNoise, title: checkedEngineTitle, next: d})
	if err == nil || !strings.Contains(err.Error(), "a different engine declaration owns this name") || len(events) != 0 || r.declares != 0 {
		t.Fatalf("product row changed: %v %v %d", err, events, r.declares)
	}
}

// Status reads a missing-program row as not ready, with or without the
// record's ownership.
func TestTheNoiseMissingProgramStatus(t *testing.T) {
	for _, owned := range []bool{true, false} {
		t.Run(fmt.Sprint("owned=", owned), func(t *testing.T) {
			j, root, d := ownedTheNoiseFixture(t)
			if !owned {
				state, _ := j.Load(context.Background())
				delete(state.EngineDeclarations, TheNoise)
				raw, _ := json.Marshal(state)
				if err := os.WriteFile(j.Path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			events := []string{}
			r := &theNoiseRegistryFake{declaration: &d, readiness: fwire.DeclarationReadinessDisabled, why: "program:missing", withdrawOutcome: fwire.DeclarationEditOutcomeApplied, events: &events}
			oldRegistry, oldCLI := setupEngineRegistry, theNoiseCLI
			setupEngineRegistry = func(context.Context) (engineRegistry, error) { return r, nil }
			theNoiseCLI = func(context.Context, ...string) error { events = append(events, "unlock"); return nil }
			t.Cleanup(func() { setupEngineRegistry, theNoiseCLI = oldRegistry, oldCLI })
			c, err := DefaultTheNoiseController(j)
			if err != nil {
				t.Fatal(err)
			}
			if status, err := c.Status(context.Background()); err != nil || status.Ready {
				t.Fatalf("status of a missing program: %+v %v", status, err)
			}
			if len(events) != 0 {
				t.Fatalf("status effected a process: %v", events)
			}
			if _, err := os.Stat(filepath.Join(root, "e", "engine.bat")); err != nil {
				t.Fatal("the engine's files did not stay")
			}
		})
	}
}
