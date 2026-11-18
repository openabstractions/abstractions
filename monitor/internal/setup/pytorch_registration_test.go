package setup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

var (
	kleinFull    = "flux2-klein-4b"
	kleinCompact = "flux2-klein-4b-compact"
	zImage       = "z-image-turbo"
)

// pairFixture is an update from 0.9.0: Setup's journal records the
// registration 0.9.0 wrote for the compact Klein and Z-Image-Turbo (the
// golden capture's declaration at this fixture's folders), the registry
// lists it, and the PyTorch engine is installed. Its seams report what is
// installed, whether the store was read, the wake lease and each models
// install, which records the set's places as pytorchd does.
type pairFixture struct {
	j         Journal
	a         Artifact
	before    fwire.DeclarationWithExtensions
	registry  *theNoiseRegistryFake
	events    *[]string
	installed []string
	read      bool
	installs  []string
	wakes     []string
	// packaged are installed sets some of whose files OA's model store
	// holds as packages alone; installedErr is a model store that cannot
	// be read.
	packaged     []string
	installedErr error
}

func newPairFixture(t *testing.T) *pairFixture {
	t.Helper()
	ctx := context.Background()
	j, state, a, _, root := pyTorchFixture(t)
	state, _, err := j.allocateStagedRoot(ctx, pyTorchComponent, state, root)
	if err != nil {
		t.Fatal(err)
	}
	writePyTorchReady(t, root)
	e := state.Effects["pytorch-engine"]
	e.Phase = Installed
	state.Effects["pytorch-engine"] = e
	before := golden090Declaration(t, a)
	state.EngineDeclarations = map[AppID]fwire.DeclarationWithExtensions{PyTorch: before}
	writePyTorchState(t, j, state)
	_, _, providerState, _, err := pyTorchFolders(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(providerState, 0o700); err != nil {
		t.Fatal(err)
	}
	events := []string{}
	f := &pairFixture{j: j, a: a, before: before, events: &events,
		registry: &theNoiseRegistryFake{declaration: &before, readiness: fwire.DeclarationReadinessIdle,
			withdrawOutcome: fwire.DeclarationEditOutcomeApplied, declareOutcome: fwire.DeclarationEditOutcomeApplied, events: &events}}
	home, err := CurrentHome()
	if err != nil {
		t.Fatal(err)
	}
	storeProgram := filepath.Join(t.TempDir(), "inventoryd.exe")
	oldStoreProgram := installedPictureStoreProgram
	installedPictureStoreProgram = func() (string, error) { return storeProgram, nil }
	t.Cleanup(func() { installedPictureStoreProgram = oldStoreProgram })
	store, err := installedPictureStoreDeclaration(home)
	if err != nil {
		t.Fatal(err)
	}
	f.registry.pictureStore = &fwire.DeclarationStateV2{
		State: fwire.DeclarationState{Declaration: store.Declaration, DeclaredBy: store.Declaration.Program,
			Readiness: fwire.DeclarationReadinessReady, Accepted: []string{"store:oa-picture"}},
		SupportedExtensions: store.SupportedExtensions,
	}
	oldRegistry, oldCLI, oldInstalled, oldRead, oldWake, oldOnDisk := setupEngineRegistry, pyTorchCLI, pictureSetsInstalled, pictureStoreRead, pictureWake, pictureSetsOnDisk
	setupEngineRegistry = func(context.Context) (engineRegistry, error) { return f.registry, nil }
	pyTorchCLI = func(_ context.Context, args ...string) error {
		if len(args) < 4 || args[0] != "models" || args[1] != "install" || args[2] != "--set" {
			t.Fatalf("unexpected effect %v", args)
		}
		f.installs = append(f.installs, args[3])
		return nil
	}
	pictureSetsInstalled = func(context.Context, Home) ([]string, error) { return slices.Clone(f.installed), f.installedErr }
	pictureSetsOnDisk = func(Home) []string {
		return slices.DeleteFunc(slices.Clone(f.installed), func(set string) bool { return slices.Contains(f.packaged, set) })
	}
	pictureStoreRead = func(context.Context) (bool, error) { return f.read, nil }
	pictureWake = func(why string) (func(), error) {
		f.wakes = append(f.wakes, why)
		return func() { f.wakes = append(f.wakes, "released") }, nil
	}
	t.Cleanup(func() {
		setupEngineRegistry, pyTorchCLI, pictureSetsInstalled, pictureStoreRead, pictureWake, pictureSetsOnDisk =
			oldRegistry, oldCLI, oldInstalled, oldRead, oldWake, oldOnDisk
	})
	return f
}

// served is the image sets the registry's PyTorch registration declares.
func (f *pairFixture) served() []string {
	if f.registry.declaration == nil {
		return nil
	}
	var out []string
	for _, m := range f.registry.declaration.Declaration.Models {
		out = append(out, m[len("image:"):])
	}
	return out
}

// golden090Declaration is the declaration 0.9.0 wrote for the compact
// Klein and Z-Image-Turbo, read from the golden capture and placed at a's
// folders and the programs beside the Panel.
func golden090Declaration(t *testing.T, a Artifact) fwire.DeclarationWithExtensions {
	t.Helper()
	raw, err := os.ReadFile(pyTorchRowsGolden)
	if err != nil {
		t.Fatal(err)
	}
	var capture struct {
		Declaration fwire.DeclarationWithExtensions `json:"declaration"`
	}
	if err := json.Unmarshal(raw, &capture); err != nil {
		t.Fatal(err)
	}
	inputs, root, state, _, err := pyTorchFolders(a)
	if err != nil {
		t.Fatal(err)
	}
	panel, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d := capture.Declaration
	d.Declaration.Program = filepath.Join(filepath.Dir(panel), "pytorchd.exe")
	place := map[string]string{"RUNTIME": filepath.Join(filepath.Dir(panel), "openabstractions.exe"), "ROOT": root,
		"STATE": state, "INPUTS/source/infer": filepath.Join(inputs, "source", "infer")}
	for i, argument := range d.Declaration.Arguments {
		if placed, ok := place[argument]; ok {
			d.Declaration.Arguments[i] = placed
		}
	}
	return d
}

var golden090Sets = []string{kleinCompact, zImage}

// At start a recorded 0.9.0 registration stays as it is, whatever is
// installed: nothing is proved, replaced or recorded.
func TestStartKeepsThe090PyTorchRegistration(t *testing.T) {
	ctx := context.Background()
	f := newPairFixture(t)
	f.installed, f.read = []string{kleinFull, kleinCompact, zImage}, true
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.served(), golden090Sets) || len(*f.events) != 0 || len(f.installs) != 0 || len(f.wakes) != 0 {
		t.Fatalf("start changed the 0.9.0 registration: served %v, events %v, installs %v", f.served(), *f.events, f.installs) // published version
	}
	recorded, err := f.j.Load(ctx)
	if err != nil || !reflect.DeepEqual(recorded.EngineDeclarations[PyTorch], f.before) {
		t.Fatalf("start rewrote the recorded declaration: %v", err)
	}
	if ready, err := pyTorchReadyForModel(ctx, f.j, zImage, false); err != nil || !ready {
		t.Fatalf("the 0.9.0 registration no longer serves Z-Image-Turbo: %v %v", ready, err) // published version
	}
}

// A set install replaces a 0.9.0 registration with the one Setup writes
// now, once, after the store was read: one edit, the installed sets proved
// under a wake lease, every offer listed, and pytorchd's line from the
// package manifest.
func TestSetInstallWritesTheCurrentPyTorchRegistrationOnce(t *testing.T) {
	ctx := context.Background()
	f := newPairFixture(t)
	// The full Klein was installed beside the two sets 0.9.0 serves.
	f.installed = []string{kleinCompact, kleinFull, zImage}
	// A set install that leaves no installed set out changes nothing.
	f.read = true
	f.installed = golden090Sets
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, true); err != nil || len(*f.events) != 0 || len(f.installs) != 0 {
		t.Fatalf("an install the 0.9.0 registration covers changed it: %v %v %v", err, *f.events, f.installs) // published version
	}
	f.read, f.installed = false, []string{kleinCompact, kleinFull, zImage}
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, true); !errors.Is(err, errPictureStoreUnread) {
		t.Fatalf("an unread store: %v", err)
	}
	if !slices.Equal(f.served(), golden090Sets) || len(*f.events) != 0 || len(f.installs) != 0 || len(f.wakes) != 0 {
		t.Fatalf("before the store is read: served %v, events %v, installs %v", f.served(), *f.events, f.installs)
	}
	f.read = true
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.served(), pyTorchImageSets()) || !slices.Equal(*f.events, []string{"replace"}) || f.registry.declares != 0 {
		t.Fatalf("after the store is read: served %v, events %v, declares %d", f.served(), *f.events, f.registry.declares)
	}
	inputs, root, state, err := pyTorchRuntime().folders(f.a)
	if err != nil {
		t.Fatal(err)
	}
	if args := f.registry.declaration.Declaration.Arguments; !slices.Equal(args, []string{"serve", "--endpoint", "{endpoint}",
		"--root", root, "--source", filepath.Join(inputs, "source", "infer"), "--state", state}) {
		t.Fatalf("pytorchd's line %q", args)
	}
	if !slices.Equal(f.installs, pyTorchImageSets()) || len(f.wakes) != 2 || f.wakes[1] != "released" || f.wakes[0] == "" {
		t.Fatalf("installs %v, wake %v", f.installs, f.wakes)
	}
	recorded, err := f.j.Load(ctx)
	if err != nil || !sameEngineDeclaration(recorded.EngineDeclarations[PyTorch], *f.registry.declaration) {
		t.Fatalf("the journal records another declaration: %v", err)
	}
	if ready, err := pyTorchReadyForModel(ctx, f.j, kleinFull, false); err != nil || !ready {
		t.Fatalf("the full Klein is not served: %v %v", ready, err)
	}
	// A listed set whose files are gone reads not served.
	f.installed = golden090Sets
	if ready, err := pyTorchReadyForModel(ctx, f.j, kleinFull, false); err != nil || ready {
		t.Fatalf("a set with no files reads served: %v %v", ready, err)
	}
	// Another install and a start change nothing.
	*f.events, f.installs = (*f.events)[:0], nil
	f.installed = pyTorchImageSets()
	for _, install := range []bool{true, false} {
		if err := reconcilePyTorchRegistration(ctx, f.j, 0, install); err != nil || len(*f.events) != 0 || len(f.installs) != 0 {
			t.Fatalf("a current registration was changed: %v %v %v", err, *f.events, f.installs)
		}
	}
}

// The owner's R24 state: the Panel declared Setup's compact-Klein
// registration on 11-09, the journal records it with an empty extension
// list, and the registry lists it back through its codec, which drops that
// list. Z-Image-Turbo's files are installed and the store is read: a set
// install recognises Setup's own registration and replaces it.
func TestR24ListedRegistrationWithoutExtensionsIsSetupsOwn(t *testing.T) {
	ctx := context.Background()
	f := newPairFixture(t)
	f.installed, f.read = pyTorchImageSets(), true
	f.registry.declaredBy = `C:\Program Files\OpenAbstractions\tools\Abstraction Panel.exe`
	args := f.before.Declaration.Arguments
	shape := []string{"serve", "--endpoint", "{endpoint}", "--runtime-program", "", "--root", "", "--source", "", "--state", "", "--image-model", kleinCompact, "--image-model", zImage, "--resource", "card:0"}
	for i := range shape {
		if shape[i] != "" && (i >= len(args) || args[i] != shape[i]) || len(args) != len(shape) {
			t.Fatalf("Setup's declaration has another shape than the owner's: %q", args)
		}
	}
	state, err := f.j.Load(ctx)
	if err != nil || state.EngineDeclarations[PyTorch].SupportedExtensions == nil {
		t.Fatalf("the journal no longer records an empty extension list: %v", err)
	}
	page, err := f.registry.Declarations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := registryRow(page, pyTorchProviderID)
	if err != nil || engine == nil || engine.SupportedExtensions != nil {
		t.Fatalf("the codec did not read the PyTorch row with an omitted extension list: %+v %v", engine, err)
	}
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.served(), pyTorchImageSets()) || !slices.Equal(*f.events, []string{"replace"}) || f.registry.declares != 0 {
		t.Fatalf("served %v, events %v, declares %d", f.served(), *f.events, f.registry.declares)
	}
	// A declaration that differs in a Setup-owned argument stays foreign.
	foreign := f.before
	foreign.Declaration.Arguments = slices.Clone(foreign.Declaration.Arguments)
	foreign.Declaration.Arguments[slices.Index(foreign.Declaration.Arguments, "--state")+1] = `C:\elsewhere`
	f.registry.declaration = &foreign
	if _, _, err := registryDeclaration(ctx, f.registry, f.before); !errors.Is(err, errForeignDeclaration) {
		t.Fatalf("a person's edited registration was claimed: %v", err)
	}
}

// An absent recorded registration stays absent: nothing is proved,
// declared or replaced, regardless of what made it absent.
func TestMissingRecordedPyTorchRegistrationStaysMissing(t *testing.T) {
	ctx := context.Background()
	f := newPairFixture(t)
	f.installed, f.read = []string{kleinCompact, zImage}, true
	f.registry.declaration = nil
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); !errors.Is(err, errEngineRegistrationMissing) ||
		len(*f.events) != 0 || len(f.installs) != 0 || f.registry.declares != 0 {
		t.Fatalf("an absent registration was recreated or reported ready: %v %v %v %d", err, *f.events, f.installs, f.registry.declares)
	}
}

func TestPresenterAndPanelPreserveListedPyTorchWithMissingProgram(t *testing.T) {
	ctx := context.Background()
	f := newPairFixture(t)
	state, err := f.j.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.EngineDeclarations = nil
	writePyTorchState(t, f.j, state)
	f.registry.readiness, f.registry.why = fwire.DeclarationReadinessDisabled, registryProgramMissing
	f.installed = []string{kleinCompact}
	// All ports in this fixture are inert. Startup must not run any PyTorch
	// installation or repair call, even with a listed row and no Setup record.
	if err := ReconcilePictureEngine(ctx, f.j); err == nil || !strings.Contains(err.Error(), registryProgramMissing) {
		t.Fatalf("Presenter did not report the missing program: %v", err)
	}
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); !errors.Is(err, errRegistryProgramMissing) {
		t.Fatalf("Panel did not preserve the existing missing-program row: %v", err)
	}
	if err := registerSetupEngine(ctx, f.j, state, engineUpkeep{engine: PyTorch, title: "PyTorch", next: f.before, inPlace: true}); !errors.Is(err, errRegistryProgramMissing) {
		t.Fatalf("the first-registration helper did not guard the existing row: %v", err)
	}
	page, err := f.registry.Declarations(ctx)
	if err != nil || page.Revision != "revision" || !slices.Equal(f.served(), golden090Sets) ||
		len(*f.events) != 0 || len(f.installs) != 0 || f.registry.declares != 0 {
		t.Fatalf("listed PyTorch registration, revision or effects changed: %v, %v, %v, %d, %v",
			f.served(), *f.events, f.installs, f.registry.declares, err)
	}
}

// Without a recorded registration the first one is the current one, once a
// set is installed.
func TestFirstPyTorchRegistrationIsTheCurrentOne(t *testing.T) {
	ctx := context.Background()
	f := newPairFixture(t)
	state, err := f.j.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.EngineDeclarations = nil
	writePyTorchState(t, f.j, state)
	f.registry.declaration = nil
	f.installed = []string{zImage, kleinCompact}
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); !errors.Is(err, errPictureStoreUnread) ||
		f.registry.declares != 0 || len(f.installs) != 0 {
		t.Fatalf("first registration began before the accepted inventory was read: %v, %d declarations, %v proofs",
			err, f.registry.declares, f.installs)
	}
	f.read = true
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); err != nil {
		t.Fatal(err)
	}
	if f.registry.declares != 1 || !slices.Equal(f.served(), pyTorchImageSets()) {
		t.Fatalf("declares %d, served %v", f.registry.declares, f.served())
	}
}

type pyTorchLostReplaceRegistry struct {
	*theNoiseRegistryFake
	lost error
}

func (r pyTorchLostReplaceRegistry) ReplacePinned(ctx context.Context, revision string, d fwire.PinnedDeclaration) (fwire.DeclarationChange, error) {
	change, err := r.theNoiseRegistryFake.ReplacePinned(ctx, revision, d)
	if err != nil {
		return change, err
	}
	return fwire.DeclarationChange{}, r.lost
}

func TestPyTorchReplacementLostReplySurvivesReopening(t *testing.T) {
	ctx := t.Context()
	f := newPairFixture(t)
	f.installed, f.read = []string{kleinCompact, kleinFull}, true
	lost := errors.New("replacement reply lost")
	registry := pyTorchLostReplaceRegistry{theNoiseRegistryFake: f.registry, lost: lost}
	setupEngineRegistry = func(context.Context) (engineRegistry, error) { return registry, nil }

	if err := reconcilePyTorchRegistration(ctx, f.j, 0, true); !errors.Is(err, lost) || !slices.Equal(*f.events, []string{"replace"}) {
		t.Fatalf("the initial replacement did not lose one applied reply: %v, %v", err, *f.events)
	}
	reopened := Journal{Path: f.j.Path, catalogOverride: f.j.catalogOverride}
	state, err := reopened.Load(ctx)
	if err != nil || state.Replacement == nil || !sameEngineDeclaration(state.EngineDeclarations[PyTorch], f.before) ||
		!sameEngineDeclaration(state.Replacement.Prior, f.before) ||
		!sameEngineDeclaration(state.Replacement.Next, *f.registry.declaration) {
		t.Fatalf("reopened Setup lost the exact recorded attempt: %+v, %v", state.Replacement, err)
	}
	pictureSetsInstalled = func(context.Context, Home) ([]string, error) {
		t.Fatal("resolving a recorded replacement opened the model pack loader")
		return nil, nil
	}
	f.read = false
	if err := reconcilePyTorchRegistration(ctx, reopened, 0, false); !errors.Is(err, errPictureStoreUnread) ||
		!slices.Equal(*f.events, []string{"replace"}) {
		t.Fatalf("an unread store did not preserve the attempt: %v, %v", err, *f.events)
	}
	stillPending, err := reopened.Load(ctx)
	if err != nil || !reflect.DeepEqual(stillPending.Replacement, state.Replacement) ||
		!sameEngineDeclaration(stillPending.EngineDeclarations[PyTorch], f.before) {
		t.Fatalf("an unread store changed the saved declaration or attempt: %+v, %v", stillPending.Replacement, err)
	}
	f.read = true
	if err := reconcilePyTorchRegistration(ctx, reopened, 0, false); err != nil || !slices.Equal(*f.events, []string{"replace"}) {
		t.Fatalf("exact readback after reopening did not settle the earlier write: %v, %v", err, *f.events)
	}
	final, err := reopened.Load(ctx)
	if err != nil || final.Replacement != nil || !sameEngineDeclaration(final.EngineDeclarations[PyTorch], *f.registry.declaration) {
		t.Fatalf("recovery did not record the exact declaration: %+v, %v", final.Replacement, err)
	}
}

// pairCatalogMovedOn makes f's journal read a later release's catalog,
// whose PyTorch engine is another package; known keeps the installed pin
// among the catalog's earlier pins.
func pairCatalogMovedOn(t *testing.T, f *pairFixture, known bool) {
	t.Helper()
	next := *f.j.catalogOverride
	next.Components = append([]Component(nil), next.Components...)
	next.PreviousInstallPins = nil
	if known {
		next.PreviousInstallPins = []KnownInstallPin{{ComponentID: "pytorch-engine", Artifact: f.a}}
	}
	for i := range next.Components {
		if next.Components[i].ID == "pytorch-engine" {
			later := f.a
			later.Version = "2.12.0"
			later.SHA256 = strings.Repeat("c", 64)
			next.Components[i].Artifact = &later
		}
	}
	f.j.catalogOverride = &next
	state, err := f.j.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if f.j.Authorize(state.Plan) == nil {
		t.Fatal("the journal's plan still matches the release catalog")
	}
}

// The owner's R23: the release catalog pins another PyTorch package than
// the one Setup installed, from an earlier release or an earlier preview
// build. A set install still replaces Setup's recorded registration from
// the receipt-matched installed engine.
func TestInstalledZImageJoinsAfterTheCatalogMovedOn(t *testing.T) {
	for _, known := range []bool{true, false} {
		t.Run(map[bool]string{true: "earlier-release-pin", false: "earlier-preview-pin"}[known], func(t *testing.T) {
			ctx := context.Background()
			f := newPairFixture(t)
			f.installed, f.read = pyTorchImageSets(), true
			pairCatalogMovedOn(t, f, known)
			if !known {
				// The preview build's package folder served Setup's transfer.
				pairInstalledBy(t, f, localPackageWork(workKey("pytorch-engine", f.a), filepath.Join(t.TempDir(), "pytorch-inputs.zip")))
			}
			if err := reconcilePyTorchRegistration(ctx, f.j, 0, true); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.served(), pyTorchImageSets()) || !slices.Equal(*f.events, []string{"replace"}) {
				t.Fatalf("served %v, events %v", f.served(), *f.events)
			}
			if !slices.Equal(f.installs, pyTorchImageSets()) {
				t.Fatalf("installs %v", f.installs)
			}
		})
	}
}

// An earlier preview build's pin never starts a first registration, and an
// installed tree that no longer matches its receipt is served by nothing new.
func TestPyTorchReconcileRefusesWhatSetupNeverRegisteredOrChanged(t *testing.T) {
	ctx := context.Background()
	f := newPairFixture(t)
	f.installed, f.read = []string{kleinCompact, zImage}, true
	state, err := f.j.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.EngineDeclarations = nil
	writePyTorchState(t, f.j, state)
	f.registry.declaration = nil
	pairCatalogMovedOn(t, f, false)
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); !errors.Is(err, errUnknownInstalledPin) || f.registry.declares != 0 || len(f.installs) != 0 {
		t.Fatalf("an unrecorded preview pin was registered: %v, declares %d, installs %v", err, f.registry.declares, f.installs)
	}

	g := newPairFixture(t)
	g.installed, g.read = pyTorchImageSets(), true
	pairCatalogMovedOn(t, g, false)
	pairInstalledBy(t, g, localPackageWork(workKey("pytorch-engine", g.a), filepath.Join(t.TempDir(), "pytorch-inputs.zip")))
	inputs, _, _, _, err := pyTorchFolders(g.a)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inputs, "source", "infer", "fixture.py"), []byte("changed after install"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reconcilePyTorchRegistration(ctx, g.j, 0, true); err == nil || errors.Is(err, errUnrecordedPin) || len(*g.events) != 0 || len(g.installs) != 0 || !slices.Equal(g.served(), golden090Sets) {
		t.Fatalf("a changed installed engine was reconciled: %v, events %v, installs %v", err, *g.events, g.installs)
	}
}

// pairInstalledBy records work as the transfer Setup installed f's PyTorch
// package by.
func pairInstalledBy(t *testing.T, f *pairFixture, work WorkIdentity) {
	t.Helper()
	state, err := f.j.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	effect := state.Effects["pytorch-engine"]
	effect.Work = &work
	state.Effects["pytorch-engine"] = effect
	writePyTorchState(t, f.j, state)
}

// An earlier pin serves Setup's registration only when Setup's own transfer
// installed it from an OpenAbstractions release asset. A pin placed in the
// journal by hand, a transfer of other bytes or a preview package of
// another asset changes nothing.
func TestPyTorchReconcileRefusesAnEarlierPinSetupNeverInstalled(t *testing.T) {
	for name, work := range map[string]func(a Artifact, dir string) *WorkIdentity{
		"hand-placed": func(Artifact, string) *WorkIdentity { return nil },
		"other-bytes": func(a Artifact, dir string) *WorkIdentity {
			a.SHA256 = strings.Repeat("b", 64)
			w := localPackageWork(workKey("pytorch-engine", a), filepath.Join(dir, "pytorch-inputs.zip"))
			return &w
		},
		"other-asset": func(a Artifact, dir string) *WorkIdentity {
			w := localPackageWork(workKey("pytorch-engine", a), filepath.Join(dir, "other-inputs.zip"))
			return &w
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPairFixture(t)
			f.installed, f.read = pyTorchImageSets(), true
			pairCatalogMovedOn(t, f, false)
			state, err := f.j.Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			effect := state.Effects["pytorch-engine"]
			effect.Work = work(f.a, t.TempDir())
			state.Effects["pytorch-engine"] = effect
			writePyTorchState(t, f.j, state)
			if err := reconcilePyTorchRegistration(context.Background(), f.j, 0, true); !errors.Is(err, errUnrecordedPin) || len(*f.events) != 0 || len(f.installs) != 0 || !slices.Equal(f.served(), golden090Sets) {
				t.Fatalf("an unrecorded pin changed the registration: %v, events %v, installs %v", err, *f.events, f.installs)
			}
		})
	}
}

// Provider kit INF-MP16: once the runtime freed a set's plain files, OA's
// model store holds them as packages and the set stays installed. A later
// engine package keeps the provider's earlier proof of that set, since its
// files are no longer on disk to read again, while a set on disk is proved
// again.
func TestPackagedSetKeepsItsProofAcrossAnEngineUpdate(t *testing.T) {
	ctx := context.Background()
	f := newPairFixture(t)
	f.installed, f.read = pyTorchImageSets(), true
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, true); err != nil || len(f.installs) != 3 {
		t.Fatalf("first install: %v %v", err, f.installs)
	}
	state, err := f.j.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for set := range state.SetsProved {
		state.SetsProved[set] = "an-earlier-package"
	}
	// The registration is declared again from nothing.
	state.EngineDeclarations = nil
	writePyTorchState(t, f.j, state)
	f.registry.declaration = nil
	f.installs, f.packaged = nil, []string{kleinCompact}
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.installs, []string{kleinFull, zImage}) || !slices.Equal(f.served(), pyTorchImageSets()) {
		t.Fatalf("installs %v, served %v", f.installs, f.served())
	}
}

// Fail open: a model store Setup cannot read keeps each set the 0.9.0
// registration serves among the installed sets, so a set whose files are
// packages stays, and a set whose files lie on disk joins it. A 0.9.0
// registration that covers them all stays as it is.
func TestUnreadableModelStoreKeepsThe090Sets(t *testing.T) {
	ctx := context.Background()
	placed := newPairFixture(t)
	placed.installed, placed.packaged, placed.read = []string{kleinCompact, zImage}, []string{kleinCompact}, true
	placed.installedErr = errors.New("the store is locked")
	if err := reconcilePyTorchRegistration(ctx, placed.j, 0, true); err != nil || len(*placed.events) != 0 {
		t.Fatalf("a covered 0.9.0 registration changed: %v %v", err, *placed.events) // published version
	}
	placed.installed = pyTorchImageSets()
	if err := reconcilePyTorchRegistration(ctx, placed.j, 0, true); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(placed.served(), pyTorchImageSets()) || !slices.Equal(placed.installs, pyTorchImageSets()) {
		t.Fatalf("with an unreadable store: served %v, installs %v", placed.served(), placed.installs)
	}
}

// Setup's line names the folders of the version it installed. After a
// package update its line for the earlier version keeps serving until the
// upkeep moves it to the new version's folders; while the update is not
// installed the earlier line stays as recorded. A start leaves a recorded
// 0.9.0 line byte-equal.
func TestSetupLineFollowsTheInstalledVersion(t *testing.T) {
	ctx := context.Background()
	f := newPairFixture(t)
	f.installed, f.read = []string{kleinCompact, kleinFull, zImage}, true
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); err != nil || len(*f.events) != 0 || !reflect.DeepEqual(*f.registry.declaration, f.before) {
		t.Fatalf("a start changed the recorded 0.9.0 line: %v %v", err, *f.events) // published version
	}
	rt := pyTorchRuntime()
	inputs, root, state, err := rt.folders(f.a)
	if err != nil {
		t.Fatal(err)
	}
	versions := filepath.Dir(filepath.Dir(root))
	earlier, err := rt.declarationAt(filepath.Join(versions, "v0", "i"), filepath.Join(versions, "v0", "c"), state)
	if err != nil {
		t.Fatal(err)
	}
	setup, err := f.j.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	setup.EngineDeclarations[PyTorch] = earlier
	update := setup.Effects[pyTorchComponent]
	update.Phase = Staged
	setup.Effects[pyTorchComponent] = update
	writePyTorchState(t, f.j, setup)
	f.registry.declaration = &earlier
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); err == nil || len(*f.events) != 0 || !reflect.DeepEqual(*f.registry.declaration, earlier) {
		t.Fatalf("an update not yet installed moved the line: %v %v", err, *f.events)
	}
	update.Phase = Installed
	setup.Effects[pyTorchComponent] = update
	writePyTorchState(t, f.j, setup)
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); err != nil || !slices.Equal(*f.events, []string{"replace"}) {
		t.Fatalf("the earlier version's line was not moved: %v %v", err, *f.events)
	}
	want := []string{"serve", "--endpoint", "{endpoint}", "--root", root, "--source", filepath.Join(inputs, "source", "infer"), "--state", state}
	if args := f.registry.declaration.Declaration.Arguments; !slices.Equal(args, want) {
		t.Fatalf("pytorchd's line %q, want %q", args, want)
	}
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); err != nil || len(*f.events) != 1 {
		t.Fatalf("the current line was written again: %v %v", err, *f.events)
	}
}

// The PyTorch package 0.9.1 installs has its own folder. The line 0.9.0
// recorded names the earlier version's: a start keeps it byte-equal and
// serving, and the next set install writes the current line once, at the
// installed version's folders.
func TestRecorded090LineOfAnEarlierPackageTakesANewSet(t *testing.T) {
	ctx := context.Background()
	f := newPairFixture(t)
	rt := pyTorchRuntime()
	_, root, state, err := rt.folders(f.a)
	if err != nil {
		t.Fatal(err)
	}
	panel, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tools, version := filepath.Dir(panel), filepath.Join(filepath.Dir(filepath.Dir(root)), "v0")
	recorded := pyTorchDeclaration090(filepath.Join(version, "i"), filepath.Join(version, "c"), state,
		filepath.Join(tools, rt.program), filepath.Join(tools, "openabstractions.exe"), golden090Sets)
	setup, err := f.j.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	setup.EngineDeclarations[PyTorch] = recorded
	writePyTorchState(t, f.j, setup)
	f.registry.declaration = &recorded
	f.installed, f.read = golden090Sets, true
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, false); err != nil || len(*f.events) != 0 || !reflect.DeepEqual(*f.registry.declaration, recorded) {
		t.Fatalf("a start changed the earlier package's line: %v %v", err, *f.events)
	}
	if ready, err := pyTorchReadyForModel(ctx, f.j, golden090Sets[0], false); err != nil || !ready {
		t.Fatalf("the earlier package's line no longer serves: %v %v", ready, err)
	}
	f.installed = []string{kleinCompact, kleinFull, zImage}
	if err := reconcilePyTorchRegistration(ctx, f.j, 0, true); err != nil || !slices.Equal(*f.events, []string{"replace"}) {
		t.Fatalf("a new set did not write the current line: %v %v", err, *f.events)
	}
	if args := f.registry.declaration.Declaration.Arguments; !slices.Contains(args, root) || !slices.Equal(f.served(), pyTorchImageSets()) {
		t.Fatalf("the line after a new set: %q serves %v", args, f.served())
	}
}
