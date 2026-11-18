package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"github.com/openabstractions/abstraction-resource/go/wake"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

const pyTorchProviderID = product.Diffusers

func pyTorchFolders(a Artifact) (inputs, component, state, models string, err error) {
	home, err := CurrentHome()
	if err != nil {
		return "", "", "", "", err
	}
	if home.Isolated {
		return "", "", "", "", errIsolatedProvider
	}
	if a.InstallIdentity != "pt" {
		return "", "", "", "", errors.New("unknown PyTorch input identity")
	}
	inputs, err = installPath(a)
	return inputs, filepath.Join(filepath.Dir(inputs), "c"), filepath.Join(home.Data, "OA", "p", "pt"),
		pyTorchModelStage(home), err
}

// pyTorchModelStage is the folder Setup stages the PyTorch starter model in
// and the provider records it where it lies: split_files/<category>/<file>.
func pyTorchModelStage(home Home) string {
	return filepath.Join(home.Data, "OA", "m", "pt", pyTorchStageFolder)
}

// Only the installed adapter receives fixed arguments from Setup. Ordinary
// source fixtures replace this seam; browser callers supply no command/path.
var pyTorchCLI = func(ctx context.Context, args ...string) error {
	if err := providerHomeAllowed(); err != nil {
		return err
	}
	status, err := EngineFeatureStatus(PyTorch)
	if err != nil || !status.Installed {
		return errors.New("add the installed PyTorch Image feature first")
	}
	panel, err := os.Executable()
	if err != nil {
		return err
	}
	command := childproc.Hidden(exec.CommandContext(ctx, filepath.Join(filepath.Dir(panel), "pytorchd.exe"), args...))
	var failure cappedReply
	command.Stdout, command.Stderr = &failure, &failure
	if err := command.Run(); err != nil {
		return providerFailure("PyTorch", failure.String(), err)
	}
	return nil
}

// planHasPyTorch reports whether the plan carries the PyTorch component,
// directly or as a package dependency.
func planHasPyTorch(plan Plan) bool {
	_, ok := planComponent(plan, "pytorch-engine")
	return ok
}

// plannedPyTorchSite resolves the approved component's site-packages and
// returns "" when the plan contains no PyTorch component.
func plannedPyTorchSite(j Journal, state State) (string, error) {
	if !planHasPyTorch(state.Plan) {
		return "", nil
	}
	a, err := j.ComponentArtifact(state, "pytorch-engine")
	if err != nil {
		return "", err
	}
	_, component, _, _, err := pyTorchFolders(a)
	if err != nil {
		return "", err
	}
	return pyTorchSitePackages(component)
}

// pyTorchSitePackages is the site-packages of the component at root, as the
// PyTorch package's manifest names it.
func pyTorchSitePackages(root string) (string, error) {
	m, err := packageManifest(pyTorchProviderID, pyTorchPackage)
	if err != nil {
		return "", err
	}
	return manifestFolder(m, root, "site-packages")
}

// The runtime input package (installer/pytorch_engine.py's ZIP of CPython,
// the lean lock's wheels and the Hummingbird source) is its own release
// component: the runner downloads it through the public job service like any
// archive package, and only when the approved plan selects this engine. It
// never searches the person's Python or wheel installations.

func pyTorchRootMatches(effect Effect, root string) error {
	if effect.ComponentRootKey == "" {
		return errors.New("Setup has no durable ownership of this PyTorch component; the folder was preserved")
	}
	key, err := identity.FileKey(root)
	if err != nil || key != effect.ComponentRootKey {
		return errors.New("the PyTorch component root was replaced or is missing; Setup preserved it")
	}
	return nil
}

// The sandbox owner reads its own manifest. Ready is reconciliation proof,
// not a claim that native execution or security qualification has passed.
func pyTorchComponentReady(effect Effect, root string) (bool, error) {
	if err := pyTorchRootMatches(effect, root); err != nil {
		return false, err
	}
	path, profile, err := pyTorchSandbox(root)
	if err != nil {
		return false, err
	}
	manifest, err := sandbox.ReadManifest(path)
	if errors.Is(err, sandbox.ErrNotInstalled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if manifest.Profile != profile {
		return false, fmt.Errorf("the sandbox at %s belongs to %s, not this component's profile %s", path, manifest.Profile, profile)
	}
	return manifest.Phase == sandbox.PhaseReady && manifest.SID != "", nil
}

// pyTorchSandbox is the sandbox manifest of the PyTorch component at root and
// the profile it must name, from the package manifest's folders and kit.
func pyTorchSandbox(root string) (path, profile string, err error) {
	m, err := packageManifest(pyTorchProviderID, pyTorchPackage)
	if err != nil {
		return "", "", err
	}
	if path, err = manifestFolder(m, root, "sandbox-manifest"); err != nil {
		return "", "", err
	}
	if m.Binding.Kit == nil {
		return "", "", fmt.Errorf("the %s package names no kit binding", m.Name)
	}
	var defaultRoot string
	if data, err := layout.AccountData(); err == nil {
		defaultRoot = filepath.Join(layout.EngineCacheRoot(data), pyTorchPackage)
	}
	profile, err = sandbox.RootProfile(pyTorchPackage, m.Binding.Kit.String(), root, defaultRoot)
	return path, profile, err
}

func (j Journal) allocatePyTorchRoot(ctx context.Context, expected State, root string) (State, bool, error) {
	effect := expected.Effects["pytorch-engine"]
	if effect.ComponentRootKey != "" {
		return expected, false, pyTorchRootMatches(effect, root)
	}
	if err := identity.LocalPathContext(ctx, root); err != nil {
		return expected, false, err
	}
	// Mkdir is the atomic absence check; an existing personal root is kept.
	if err := os.Mkdir(root, 0700); err != nil {
		return expected, false, fmt.Errorf("existing PyTorch component data is preserved: %w", err)
	}
	key, err := identity.FileKey(root)
	if err != nil {
		return expected, false, err
	}
	var saved State
	err = cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if state.Plan.ID != expected.Plan.ID || state.ApprovedPlanID != state.Plan.ID || !reflect.DeepEqual(state.Effects["pytorch-engine"], effect) || effect.Phase != Staged {
			return nil, errors.New("PyTorch allocation approval changed; preserve the unrecorded root for inspection")
		}
		if err := j.Authorize(state.Plan); err != nil {
			return nil, err
		}
		current, err := identity.FileKey(root)
		if err != nil || current != key {
			return nil, errors.New("the allocated PyTorch root changed before its journal receipt")
		}
		effect.ComponentRootKey, effect.Revision = key, effect.Revision+1
		state.Effects["pytorch-engine"] = effect
		saved = state
		return json.Marshal(state)
	})
	// A failed CAS leaves the folder untouched and never invokes the CLI.
	if err != nil {
		return expected, false, err
	}
	return saved, true, nil
}

func (r Runner) preparePyTorchComponent(ctx context.Context, state State, a Artifact, inputs string) (State, error) {
	return r.installPyTorchComponent(ctx, state, a, inputs, false)
}

func (r Runner) installPyTorchComponent(ctx context.Context, state State, a Artifact, inputs string, explicitRetry bool) (State, error) {
	controller, err := DefaultPyTorchController(r.Journal)
	if err != nil {
		return state, err
	}
	if r.crashAfter != nil {
		if err := r.crashAfter("before-pytorch-provider-operation"); err != nil {
			return state, err
		}
	}
	result := state
	err = controller.withProviderOperation(ctx, func() error {
		current, err := r.Journal.Load(ctx)
		if err != nil {
			return err
		}
		result = current
		if current.Plan.ID != state.Plan.ID || !reflect.DeepEqual(current.Effects["pytorch-engine"], state.Effects["pytorch-engine"]) {
			return errors.New("PyTorch component approval changed while waiting; reload before retry")
		}
		result, err = r.installPyTorchComponentLocked(ctx, current, a, inputs, explicitRetry)
		return err
	})
	return result, err
}

func (r Runner) installPyTorchComponentLocked(ctx context.Context, state State, a Artifact, inputs string, explicitRetry bool) (State, error) {
	current, err := r.Journal.ComponentArtifact(state, "pytorch-engine")
	if err != nil || current != a || state.ApprovedPlanID != state.Plan.ID || !planHasPyTorch(state.Plan) || state.Effects["pytorch-engine"].Phase != Staged || state.Effects["pytorch-engine"].Removing {
		return state, errors.New("approve the current fixed PyTorch package plan first")
	}
	if ok, err := ArchiveInstalled(a, inputs); err != nil || !ok {
		return state, errors.New("the approved PyTorch input tree changed")
	}
	want, component, providerState, _, err := pyTorchFolders(a)
	if err != nil || !samePrivatePath(inputs, want) {
		return state, errors.New("PyTorch inputs differ from the fixed approved package path")
	}
	effect := state.Effects["pytorch-engine"]
	if effect.ComponentRootKey != "" {
		ready, err := pyTorchComponentReady(effect, component)
		if err != nil || ready {
			return state, err
		}
	}
	if effect.ComponentRootKey != "" || explicitRetry {
		return state, fmt.Errorf("The files in %s can't be safely reused, so nothing was changed.", component)
	}
	state, _, err = r.Journal.allocatePyTorchRoot(ctx, state, component)
	if err != nil {
		return state, err
	}
	if err := pyTorchCLI(ctx, "setup", "install", "--root", component, "--python-home", filepath.Join(inputs, "python"),
		"--wheels", filepath.Join(inputs, "wheels"), "--source", filepath.Join(inputs, "source", "infer"), "--state", providerState); err != nil {
		return state, err
	}
	ready, err := pyTorchComponentReady(state.Effects["pytorch-engine"], component)
	if err != nil || !ready {
		return state, errors.New("PyTorch's CLI did not leave a same-root Ready component")
	}
	return state, nil
}

func ownedPyTorchRoot(ctx context.Context, journal Journal) (State, Artifact, string, error) {
	state, err := journal.Load(ctx)
	if err != nil {
		return state, Artifact{}, "", err
	}
	a, err := journal.ComponentArtifact(state, "pytorch-engine")
	if err != nil || state.ApprovedPlanID != state.Plan.ID || !planHasPyTorch(state.Plan) || !slices.Contains([]Phase{Staged, Checked, Installed}, state.Effects["pytorch-engine"].Phase) {
		return state, a, "", errors.New("Setup has no current approved PyTorch installation")
	}
	inputs, root, _, _, err := pyTorchFolders(a)
	if err != nil {
		return state, a, "", err
	}
	if ok, err := archiveInstalled(a, inputs); err != nil || !ok {
		return state, a, "", errors.New("the journal-owned PyTorch input package changed")
	}
	if err := pyTorchRootMatches(state.Effects["pytorch-engine"], root); err != nil {
		return state, a, "", err
	}
	return state, a, root, nil
}

// PyTorchEngineInstalled checks the existing engine package and owned
// root. It does not require a prepared image model or start the engine.
func PyTorchEngineInstalled(ctx context.Context, journal Journal) bool {
	state, _, _, err := ownedPyTorchRoot(ctx, journal)
	effect := state.Effects["pytorch-engine"]
	return err == nil && effect.Phase == Installed && !effect.Removing
}

func ownedPyTorch(ctx context.Context, journal Journal) (State, Artifact, string, error) {
	state, a, root, err := ownedPyTorchRoot(ctx, journal)
	if err != nil {
		return state, a, root, err
	}
	if state.Effects["pytorch-engine"].Phase != Installed || state.Effects["pytorch-engine"].Removing {
		return state, a, root, errors.New("the owned PyTorch component has not completed installation")
	}
	ready, err := pyTorchComponentReady(state.Effects["pytorch-engine"], root)
	if err != nil || !ready {
		return state, a, "", errors.New("the journal-owned PyTorch component is not Ready at its original identity")
	}
	return state, a, root, nil
}

// installedPyTorch is the PyTorch installation Setup's registration follows
// after an upgrade, when this release's catalog may pin another engine
// package: the approved plan's installed package by a pin this release
// knows (knownInstalledArtifact). While Setup's registration of it is
// recorded, an earlier pin the journal holds is that installation too,
// when Setup's own transfer installed it (setupInstalledPin). The
// installed tree must still match its receipt, its root and its Ready
// manifest. It authorizes no install: the reconcile changes only which
// pinned picture sets the recorded registration serves.
func installedPyTorch(ctx context.Context, journal Journal) (State, Artifact, error) {
	state, err := journal.Load(ctx)
	if err != nil {
		return state, Artifact{}, err
	}
	effect := state.Effects["pytorch-engine"]
	if effect.Phase != Installed || effect.Removing {
		return state, Artifact{}, errors.New("the owned PyTorch component has not completed installation")
	}
	a, err := journal.knownInstalledArtifact(state, "pytorch-engine")
	if _, recorded := state.EngineDeclarations[PyTorch]; recorded && errors.Is(err, errUnknownInstalledPin) {
		if a, err = activeArtifact(state, "pytorch-engine"); err == nil {
			err = setupInstalledPin(effect, "pytorch-engine", a)
		}
	}
	if err != nil {
		return state, a, fmt.Errorf("Setup's PyTorch installation: %w", err)
	}
	inputs, root, _, _, err := pyTorchFolders(a)
	if err != nil {
		return state, a, err
	}
	if ok, err := archiveInstalled(a, inputs); err != nil || !ok {
		return state, a, errors.New("the journal-owned PyTorch input package changed")
	}
	ready, err := pyTorchComponentReady(effect, root)
	if err != nil || !ready {
		return state, a, errors.New("the journal-owned PyTorch component is not Ready at its original identity")
	}
	return state, a, nil
}

// errUnrecordedPin refuses an earlier pin Setup's own transfer did not record.
var errUnrecordedPin = errors.New("the installed package pin is not one Setup installed from an OpenAbstractions catalog or preview package")

// setupInstalledPin checks that an earlier pin the journal holds is one
// Setup's runner installed from an OpenAbstractions release asset: the pin
// is complete, names an OpenAbstractions release asset, and the installed
// effect's transfer carries the work key Setup derives from the pin's bytes
// (workKey). A preview package's transfer names that same asset in the
// build's package folder. A pin placed in the journal by hand has no such
// transfer.
func setupInstalledPin(effect Effect, componentID string, a Artifact) error {
	name, ok := releaseAssetName(a.URL)
	if !ok || a.validate() != nil || effect.Work == nil || effect.Work.Key != workKey(componentID, a) {
		return errUnrecordedPin
	}
	if isLocalPackageWork(*effect.Work) && filepath.Base(effect.Work.OperationsBinding.Endpoint) != name {
		return errUnrecordedPin
	}
	return nil
}

// pyTorchDeclaration serves sets, the pair of installed image sets one
// engine process holds (pyTorchPair), in that order.
func pyTorchDeclaration(inputs, root, state, program, runtimeProgram string, sets []string) fwire.DeclarationWithExtensions {
	arguments := []string{"serve", "--endpoint", "{endpoint}", "--runtime-program", runtimeProgram,
		"--root", root, "--source", filepath.Join(inputs, "source", "infer"), "--state", state}
	var models []string
	for _, set := range sets {
		arguments = append(arguments, "--image-model", set)
		models = append(models, "image:"+set)
	}
	arguments = append(arguments, "--resource", pyTorchResource)
	return fwire.DeclarationWithExtensions{Declaration: fwire.Declaration{Name: pyTorchProviderID, Program: program,
		Arguments: arguments,
		Endpoint:  pyTorchProviderID, Transport: fwire.DeclarationTransportNative,
		Contracts: []string{"abstraction.inference/image@1", "abstraction.storage/content-reader@1", "abstraction.storage/content-writer@1"},
		Resources: []string{pyTorchResource, "profile:image"}, Models: models,
		Activation: fwire.ActivationOnDemand, Role: fwire.DeclarationRoleProvider}, SupportedExtensions: []fwire.DeclarationExtension{}}
}

// pyTorchResource is the card a PyTorch launch leases.
const pyTorchResource = "card:0"

// pyTorchStageFolder is the folder below Setup's PyTorch model folder that
// the sets are staged in: the name of the first picture model Setup offered.
const pyTorchStageFolder = "flux2-klein-4b"

// pyTorchImageSets are the names of the PyTorch package's picture offers, in
// the package's order.
func pyTorchImageSets() []string {
	var names []string
	for _, offer := range product.CatalogEngineOffers(pyTorchPackage) {
		if slices.Contains(offer.Modalities, "image") {
			names = append(names, offer.Model)
		}
	}
	return names
}

// pyTorchPairSize is how many image sets one engine process serves
// (pytorch CONTRACT.md PYTORCH-T10).
const pyTorchPairSize = 2

// pyTorchPair is the image sets Setup's registration serves: of the
// installed sets, the person's default picture model first, then the
// engine's pinned table order, two at most. An installed set beyond them is
// held and served by nothing (router ROUTE-H2).
func pyTorchPair(installed []string, preferred string) []string {
	var order []string
	for _, name := range pyTorchImageSets() {
		if slices.Contains(installed, name) {
			order = append(order, name)
		}
	}
	if i := slices.Index(order, preferred); i > 0 {
		order = append([]string{preferred}, slices.Delete(order, i, i+1)...)
	}
	if len(order) > pyTorchPairSize {
		order = order[:pyTorchPairSize]
	}
	return order
}

// pictureSetsInstalled is the image sets every file of which lies in OA's
// picture folder at its pinned size, by the store's own rule
// (pictureCatalogue.complete), or is held as an admitted package in OA's
// model store once the runtime removed its plain file (provider kit
// INF-MP16, "Listing"). A model store that cannot be read is the error;
// the caller then counts the sets on disk and the sets it serves. An
// isolated home reads no model store. Tests replace it.
var pictureSetsInstalled = func(ctx context.Context, home Home) ([]string, error) {
	files, models := pictureStoreCatalogue()
	var packaged map[string]bool
	if !home.Isolated {
		var err error
		if packaged, err = picturePackaged(ctx); err != nil {
			return nil, err
		}
	}
	return picturesComplete(newPictureCatalogue(files, models), pictureStoreRoot(home), packaged), nil
}

// pictureSetsOnDisk is the image sets every file of which lies in OA's
// picture folder at its pinned size. Tests replace it.
var pictureSetsOnDisk = func(home Home) []string {
	files, models := pictureStoreCatalogue()
	return newPictureCatalogue(files, models).completeAt(pictureStoreRoot(home))
}

// pictureDefaultPolicy is the account's picture default (INF-R1's generic
// name for the image profile).
const pictureDefaultPolicy = "oa-image-default"

// pictureDefaultModel is the first candidate of the person's picture
// default (oa-image-default), or "" when none is set. A default that could
// not be read is an error, so a failed read never reorders the pair or
// drops the default from it. Tests replace it.
var pictureDefaultModel = func(ctx context.Context) (string, error) {
	operator, err := discoverRuntime().ResolveInferenceSelectionOperatorV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return "", err
	}
	read, err := operator.ReadAccountDefault(ctx, pictureDefaultPolicy)
	if err != nil {
		return "", err
	}
	switch read.Outcome {
	case iwire.SelectionReadOutcomeUnknown:
		return "", nil
	case iwire.SelectionReadOutcomeFound:
		if read.Policy == nil || len(read.Policy.Candidates) == 0 {
			return "", nil
		}
		return read.Policy.Candidates[0].Model, nil
	}
	return "", errors.New("the picture default could not be read: " + read.Outcome.String())
}

// pictureStoreRead verifies every page of the storage inventory's current
// picture snapshot. Its caller separately brackets the snapshot in Registry.
var pictureStoreRead = func(ctx context.Context) (bool, error) {
	inventory, err := discoverRuntime().ResolveStorageInventory(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return false, err
	}
	return readPictureInventorySnapshot(ctx, inventory)
}

type pictureInventoryReader interface {
	ListStore(context.Context, string, string, int64) (content.InventoryPage, error)
}

func readPictureInventorySnapshot(ctx context.Context, inventory pictureInventoryReader) (bool, error) {
	var cursor, revision string
	seen := make(map[string]bool)
	for ctx.Err() == nil {
		page, err := inventory.ListStore(ctx, storeconfig.SetupPictureStore, cursor, 128)
		if err != nil {
			return false, err
		}
		if page.Outcome != content.InventoryOutcomePage {
			return false, errPictureStoreInventory
		}
		if cursor == "" {
			revision = page.Cursor
			if len(page.Stores) != 1 || page.Stores[0].Name != storeconfig.SetupPictureStore || !page.Stores[0].Present || len(page.Stores[0].Errors) != 0 {
				return false, errPictureStoreInventory
			}
		} else if page.Cursor != revision || len(page.Stores) != 0 {
			return false, errPictureStoreInventory
		}
		if page.Complete {
			return page.Continuation == "", nil
		}
		if page.Continuation == "" || seen[page.Continuation] {
			return false, errPictureStoreInventory
		}
		cursor = page.Continuation
		seen[cursor] = true
	}
	return false, ctx.Err()
}

// pictureWake holds the machine awake while Setup proves picture model
// files, naming why; the release ends it. Tests replace it.
var pictureWake = func(why string) (func(), error) {
	lease, err := (wake.Holder{}).Hold("OpenAbstractions Setup", why)
	if err != nil {
		return nil, err
	}
	return func() {
		//unchecked: the proof is over; a release that fails leaves the lease to lapse unrenewed
		lease.Release()
	}, nil
}

// errPictureStoreUnread keeps Setup's earlier registration while the
// storage inventory has not read OA's picture store.
var errPictureStoreUnread = errors.New("OpenAbstractions' picture model folder has not been read yet; the earlier picture engine registration stays")

// pyTorchDeclarationSets are the image sets a registered declaration
// serves, when it is Setup's own declaration for a, or nil.
func pyTorchDeclarationSets(declaration fwire.DeclarationWithExtensions, a Artifact) ([]string, error) {
	var sets []string
	args := declaration.Declaration.Arguments
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--image-model" {
			sets = append(sets, args[i+1])
		}
	}
	if len(sets) == 0 || len(sets) > pyTorchPairSize {
		return nil, nil
	}
	for _, name := range sets {
		if !slices.Contains(pyTorchImageSets(), name) {
			return nil, nil
		}
	}
	expected, err := expectedPyTorchDeclaration(a, sets)
	if err != nil {
		return nil, err
	}
	if !sameEngineDeclaration(declaration, expected) {
		return nil, nil
	}
	return sets, nil
}

func recordedPyTorchSets(declaration fwire.DeclarationWithExtensions, a Artifact) ([]string, error) {
	sets, err := pyTorchDeclarationSets(declaration, a)
	if err != nil {
		return nil, err
	}
	if len(sets) == 0 {
		return nil, errPyTorchRegistrationUnrecognized
	}
	return sets, nil
}

// pyTorchDeclarationSet is the set a registered declaration serves first,
// when it is Setup's own declaration for a, or "".
func pyTorchDeclarationSet(declaration fwire.DeclarationWithExtensions, a Artifact) (string, error) {
	sets, err := pyTorchDeclarationSets(declaration, a)
	if err != nil || len(sets) == 0 {
		return "", err
	}
	return sets[0], nil
}

// PyTorchServedModel is the picture model Setup's PyTorch registration
// serves first, from the journal's recorded declaration, or "" when none is
// recorded.
func PyTorchServedModel(ctx context.Context, journal Journal) (string, error) {
	state, err := journal.Load(ctx)
	if err != nil {
		return "", err
	}
	declaration, ok := state.EngineDeclarations[PyTorch]
	if !ok {
		return "", nil
	}
	a, err := journal.ComponentArtifact(state, "pytorch-engine")
	if err != nil {
		return "", err
	}
	return pyTorchDeclarationSet(declaration, a)
}

func expectedPyTorchDeclaration(a Artifact, sets []string) (fwire.DeclarationWithExtensions, error) {
	inputs, root, state, _, err := pyTorchFolders(a)
	if err != nil {
		return fwire.DeclarationWithExtensions{}, err
	}
	panel, err := os.Executable()
	if err != nil {
		return fwire.DeclarationWithExtensions{}, err
	}
	return pyTorchDeclaration(inputs, root, state, filepath.Join(filepath.Dir(panel), "pytorchd.exe"), filepath.Join(filepath.Dir(panel), "openabstractions.exe"), sets), nil
}

// pyTorchModelsInstallArgs records the staged set in the provider. The
// job service hard-links each verified download into the stage (JOB-A17),
// so the staged file's other name lies in the runtime's job store; the
// provider admits that store among OA's own roots (modelplace.OwnedRoots)
// when it protects the set folder (identity ID-D3, KIT-M3).
func pyTorchModelsInstallArgs(model, models, state string) []string {
	return []string{"models", "install", "--set", model, "--from", models, "--models-root", filepath.Dir(models),
		"--state", state}
}

func checkPyTorchConfigureFiles(ctx context.Context, plan ModelPlan, state ModelState, models string) error {
	for _, asset := range plan.Assets {
		effect := state.Effects[asset.ID]
		if effect.Phase != Verified || effect.Shared || !samePrivatePath(effect.StagedPath, asset.reviewedStagePath(models)) {
			return fmt.Errorf("PyTorch model file %s differs from its fixed verified stage", asset.Path)
		}
		if err := checkModelStage(ctx, effect.StagedPath, asset.Download); err != nil {
			return fmt.Errorf("check PyTorch model file %s: %w", asset.Path, err)
		}
	}
	return nil
}

// pictureStoreWait bounds how long a preparation waits for the storage
// inventory to read OA's picture store before replacing a registration.
var pictureStoreWait = 2 * time.Minute

var (
	errPyTorchRegistrationMissing      = errors.New("the PyTorch registration is missing")
	errPyTorchRegistrationUnrecognized = errors.New("Setup's saved PyTorch registration is unrecognized")
)

// checkPyTorchConfigureRegistration uses Configure's store snapshot. First
// setup and files-only choices allow an absent declaration if Setup has no
// saved declaration to protect.
func checkPyTorchConfigureRegistration(page fwire.DeclarationListV2, state State, requireRecorded bool) error {
	prior, recorded := state.EngineDeclarations[PyTorch]
	if !recorded && !requireRecorded {
		row, err := pictureRegistryRow(page, pyTorchProviderID)
		if err != nil || row == nil {
			return err
		}
	}
	pending := state.PyTorchReplacement
	if pending != nil {
		// Only a valid saved attempt lets its exact new row pass in place
		// of the recorded one (engine ruling, question 16).
		a, err := activeArtifact(state, "pytorch-engine")
		if err != nil {
			return fmt.Errorf("PyTorch: %w", err)
		}
		if err := validatePyTorchReplacement(state, *pending, a); err != nil {
			return err
		}
	}
	err := diagnoseListedPyTorch(page, state, prior)
	if pending != nil && errors.Is(err, errForeignDeclaration) {
		return diagnoseListedPyTorch(page, state, pending.Next)
	}
	return err
}

// reconcilePyTorchRegistration brings Setup's PyTorch registration to the
// pair of installed sets (pyTorchPair). A first registration is declared.
// A registration Setup recorded and the registry still lists is replaced
// in one edit, and only once the storage inventory has read OA's picture
// store, waiting up to wait for it: the router never hides a model the
// registration listed. Until then the registration stays. A registration
// the registry no longer lists or lists disabled stays so. Each set of the
// new pair is proved once per engine package (pyTorchProveSets).
func reconcilePyTorchRegistration(ctx context.Context, journal Journal, wait time.Duration) error {
	owned, a, err := installedPyTorch(ctx, journal)
	if err != nil {
		return err
	}
	home, err := CurrentHome()
	if err != nil {
		return err
	}
	if owned.PyTorchReplacement != nil {
		return reconcilePyTorchReplacement(ctx, journal, home, owned, a, wait)
	}
	preferred, err := pictureDefaultModel(ctx)
	if err != nil {
		return err
	}
	prior, recorded := owned.EngineDeclarations[PyTorch]
	installed, err := pictureSetsInstalled(ctx, home)
	if err != nil {
		// Fail open: a model store Setup cannot read counts the sets whose
		// files lie on disk and keeps each set the registration serves, so
		// a set whose files are packages stays served and a set placed now
		// joins it.
		log.Printf("setup: the picture sets count by their files and the PyTorch registration keeps its sets: %v", err)
		installed = pictureSetsOnDisk(home)
		if recorded {
			if served, servedErr := pyTorchDeclarationSets(prior, a); servedErr == nil {
				for _, set := range served {
					if !slices.Contains(installed, set) {
						installed = append(installed, set)
					}
				}
			}
		}
	}
	wanted := pyTorchPair(installed, preferred)
	if len(wanted) == 0 {
		if recorded {
			page, err := readPictureSetupDeclarations(ctx)
			if err != nil {
				return err
			}
			return diagnoseListedPyTorch(page, owned, prior)
		}
		return nil
	}
	next, err := expectedPyTorchDeclaration(a, wanted)
	if err != nil {
		return err
	}
	store, err := installedPictureStoreDeclaration(home)
	if err != nil {
		return err
	}
	if !recorded {
		registry, err := setupEngineRegistry(ctx)
		if err != nil {
			return err
		}
		if _, found, err := registryDeclaration(ctx, registry, next); err != nil {
			return err
		} else if found {
			return errForeignDeclaration
		}
		if _, err := waitPictureStoreRead(ctx, registry, store, wait); err != nil {
			return err
		}
		if err := pyTorchProveSets(ctx, journal, a, wanted); err != nil {
			return err
		}
		return registerSetupEngine(ctx, journal, owned, PyTorch, next)
	}
	served, err := recordedPyTorchSets(prior, a)
	if err != nil {
		return err
	}
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return err
	}
	// A changed row is never adopted without Setup's exact saved attempt
	// (engine ruling, question 16).
	page, found, err := registryDeclaration(ctx, registry, prior)
	if err != nil {
		return err
	} else if !found {
		return errPyTorchRegistrationMissing
	}
	if err := checkListedPyTorchRegistration(page, prior); err != nil {
		return err
	}
	if slices.Equal(served, wanted) {
		return nil
	}
	if _, err := waitPictureStoreRead(ctx, registry, store, wait); err != nil {
		return err
	}
	if err := pyTorchProveSets(ctx, journal, a, wanted); err != nil {
		return err
	}
	page, found, err = registryDeclaration(ctx, registry, prior)
	if err != nil {
		return err
	}
	if !found {
		return errPyTorchRegistrationMissing
	}
	row, err := pictureRegistryRow(page, pyTorchProviderID)
	if err != nil {
		return err
	}
	if row == nil {
		return errPyTorchRegistrationMissing
	}
	if err := pictureRegistrationBlocked(row.State); err != nil {
		return err
	}
	if err := confirmPictureStoreForWrite(ctx, registry, store, page.Revision); err != nil {
		return err
	}
	pending := pyTorchReplacement{Prior: prior, Next: next}
	if err := journal.changePyTorchReplacement(ctx, owned.Plan.ID, a, pending, recordPyTorchReplacement); err != nil {
		return err
	}
	change, err := registry.ReplacePinned(ctx, page.Revision, fwire.PinnedDeclaration{Declaration: next.Declaration, SupportedExtensions: next.SupportedExtensions})
	if err != nil {
		return err
	}
	if change.Outcome != fwire.DeclarationEditOutcomeApplied {
		refused := errors.New("the registry did not replace the picture engine registration: " + change.Outcome.String() + " " + change.Reason)
		if change.Outcome == fwire.DeclarationEditOutcomeConflict || change.Outcome == fwire.DeclarationEditOutcomeInvalid {
			return errors.Join(refused, journal.changePyTorchReplacement(ctx, owned.Plan.ID, a, pending, discardPyTorchReplacement))
		}
		return refused
	}
	return journal.changePyTorchReplacement(ctx, owned.Plan.ID, a, pending, adoptPyTorchReplacement)
}

func reconcilePyTorchReplacement(ctx context.Context, journal Journal, home Home, owned State, a Artifact, wait time.Duration) error {
	pending := *owned.PyTorchReplacement
	if err := validatePyTorchReplacement(owned, pending, a); err != nil {
		return err
	}
	store, err := installedPictureStoreDeclaration(home)
	if err != nil {
		return err
	}
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return err
	}
	page, err := waitPictureStoreRead(ctx, registry, store, wait)
	if err != nil {
		return err
	}
	if err := checkListedPyTorchRegistration(page, pending.Next); err != nil {
		return fmt.Errorf("%w: the earlier PyTorch replacement has no exact readback: %w", errPictureStoreInventory, err)
	}
	return journal.changePyTorchReplacement(ctx, owned.Plan.ID, a, pending, adoptPyTorchReplacement)
}

// pyTorchProveSets records each set in the provider where its files lie
// (pytorchd models install), which reads every file once: about 24 GB for
// Z-Image-Turbo beside a Klein set. A set proved for the current engine
// package and still proved in the provider is not read again. The proof
// runs under a wake lease naming why.
func pyTorchProveSets(ctx context.Context, journal Journal, a Artifact, sets []string) error {
	_, _, state, models, err := pyTorchFolders(a)
	if err != nil {
		return err
	}
	current, err := journal.Load(ctx)
	if err != nil {
		return err
	}
	home, err := CurrentHome()
	if err != nil {
		return err
	}
	onDisk := pictureSetsOnDisk(home)
	held, storeErr := pictureSetsInstalled(ctx, home)
	if storeErr != nil {
		// Fail open: a set proved before for this component stays proved.
		log.Printf("setup: PyTorch sets: model store unreadable, keeping earlier proofs: %v", storeErr)
		held = nil
		for _, name := range sets {
			if current.PyTorchProved[name] == a.SHA256 {
				held = append(held, name)
			}
		}
	}
	var todo []string
	for _, name := range sets {
		if !slices.Contains(pyTorchImageSets(), name) {
			return errors.New("no reviewed PyTorch set is named " + name)
		}
		proven := slices.Contains(held, name)
		if current.PyTorchProved[name] == a.SHA256 && proven {
			continue
		}
		if proven && !slices.Contains(onDisk, name) {
			// The runtime freed some of the set's plain files, and OA's
			// model store holds them as packages the engine fills from
			// (provider kit INF-MP16): the provider's earlier proof of
			// where the set lies stands.
			continue
		}
		// models install is idempotent over held files: it records where
		// they lie and copies nothing.
		todo = append(todo, name)
	}
	if len(todo) == 0 {
		return nil
	}
	if release, err := pictureWake("proving the picture model files for the PyTorch engine"); err == nil {
		defer release()
	}
	for _, name := range todo {
		if err := pyTorchCLI(ctx, pyTorchModelsInstallArgs(name, models, state)...); err != nil {
			return err
		}
		if err := journal.recordPyTorchProved(ctx, name, a.SHA256); err != nil {
			return err
		}
	}
	return nil
}

// recordPyTorchProved records set as proved for the engine package pkg.
func (j Journal) recordPyTorchProved(ctx context.Context, set, pkg string) error {
	return cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if state.PyTorchProved == nil {
			state.PyTorchProved = map[string]string{}
		}
		state.PyTorchProved[set] = pkg
		return json.Marshal(state)
	})
}

type pyTorchReplacement struct {
	Prior fwire.DeclarationWithExtensions `json:"prior"`
	Next  fwire.DeclarationWithExtensions `json:"next"`
}

func validatePyTorchReplacement(state State, pending pyTorchReplacement, artifact Artifact) error {
	prior, owned := state.EngineDeclarations[PyTorch]
	if !owned || prior.Declaration.Name != pyTorchProviderID || !reflect.DeepEqual(prior, pending.Prior) ||
		pending.Next.Declaration.Name != pyTorchProviderID || sameEngineDeclaration(prior, pending.Next) {
		return errForeignDeclaration
	}
	for _, declaration := range []fwire.DeclarationWithExtensions{prior, pending.Next} {
		sets, err := pyTorchDeclarationSets(declaration, artifact)
		if err != nil {
			return err
		}
		if len(sets) == 0 || len(sets) == 2 && sets[0] == sets[1] {
			return errForeignDeclaration
		}
	}
	return nil
}

type pyTorchReplacementAction uint8

const (
	recordPyTorchReplacement pyTorchReplacementAction = iota
	discardPyTorchReplacement
	adoptPyTorchReplacement
)

// changePyTorchReplacement records an attempted edit or settles its exact
// result alongside the declaration it replaced.
func (j Journal) changePyTorchReplacement(ctx context.Context, planID string, artifact Artifact, pending pyTorchReplacement, action pyTorchReplacementAction) error {
	return cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if state.Plan.ID != planID {
			return nil, errors.New("the PyTorch plan changed during its replacement")
		}
		if err := validatePyTorchReplacement(state, pending, artifact); err != nil {
			return nil, err
		}
		if action != recordPyTorchReplacement {
			if !reflect.DeepEqual(state.PyTorchReplacement, &pending) {
				return nil, errors.New("the PyTorch replacement intent changed")
			}
			if action == adoptPyTorchReplacement {
				state.EngineDeclarations[PyTorch] = pending.Next
			}
			state.PyTorchReplacement = nil
		} else {
			if state.PyTorchReplacement != nil {
				return nil, errors.New("an earlier PyTorch replacement has no exact readback")
			}
			state.PyTorchReplacement = &pending
		}
		return json.Marshal(state)
	})
}

func sharedPictureRuntime() starterPictureRecipe {
	return starterPictureRecipe{
		engine: PyTorch, plan: PyTorchModelPlan, fixedController: livePictureController,
		fixedFactory: func(journal Journal) (ModelController, error) {
			return PyTorchServedController(context.Background(), journal)
		},
		servedModel: PyTorchServedModel, starterJournal: "model-pytorch-compact.json", starterOfferJournal: true,
		reviewedLayout: true,
		catalog:        catalogPictureRecipe{packageProof: sharedPicturePackageProof, pictureStore: true},
		extraOffers: []pictureOfferRecipe{
			{plan: PyTorchFullModelPlan, journal: "model-pytorch.json", caption: "Full precision, larger"},
			{plan: PyTorchZImageModelPlan, journal: "model-pytorch-zimage.json", caption: "Photorealistic"},
		},
	}
}

func sharedPicturePackageProof(_ context.Context, journal Journal, state State, declaration fwire.DeclarationWithExtensions, plan ModelPlan) (catalogPicturePackage, error) {
	component := optimizedEngine.Component
	effect := state.Effects[component]
	artifact, err := journal.ComponentArtifact(state, component)
	if err != nil || effect.Phase != Installed || effect.Removing {
		return catalogPicturePackage{}, errors.New("The current PyTorch package is unavailable in the approved Setup record.")
	}
	sets, err := pyTorchDeclarationSets(declaration, artifact)
	if err != nil || !slices.Contains(sets, plan.Model) {
		return catalogPicturePackage{}, errors.New("The live PyTorch declaration differs from the reviewed engine and model.")
	}
	inputs, root, _, _, err := pyTorchFolders(artifact)
	if err != nil {
		return catalogPicturePackage{}, errors.New("The current PyTorch package paths could not be checked.")
	}
	receipt, err := ArchiveReceiptMatches(artifact, inputs)
	if err != nil || !receipt {
		return catalogPicturePackage{}, errors.New("The current PyTorch package receipt could not be checked.")
	}
	owned, err := pyTorchComponentReady(effect, root)
	if err != nil || !owned {
		return catalogPicturePackage{}, errors.New("The installed PyTorch component does not match its saved root and sandbox.")
	}
	return catalogPicturePackage{artifact: artifact, rootKey: effect.ComponentRootKey}, nil
}

// DefaultPyTorchController prepares the PyTorch engine's starter picture
// model, the compact FLUX.2 Klein.
func DefaultPyTorchController(journal Journal) (ModelController, error) {
	return DefaultPyTorchChoiceController(journal, PyTorchModelPlan())
}

// PyTorchServedController is the controller of the Klein plan the PyTorch
// engine serves: the full-precision one once prepared, else the compact
// starter. A prepared full-precision Klein makes the engine's picture model
// prepared, so the compact files are never fetched beside it unasked.
func PyTorchServedController(ctx context.Context, journal Journal) (ModelController, error) {
	full := PyTorchFullModelPlan()
	prepared, err := PictureModelConfigured(ctx, journal, full)
	if err != nil {
		return ModelController{}, err
	}
	if prepared {
		return DefaultPyTorchChoiceController(journal, full)
	}
	return DefaultPyTorchController(journal)
}

// DefaultPyTorchChoiceController prepares one picture model Setup offers
// with the PyTorch engine (PictureModelOffers). Each is staged in the one
// shared folder the host's model-paths file names, under one provider
// operation lock. A Klein plan is installed into the provider; a
// host-only plan is ready once its files are staged.
func DefaultPyTorchChoiceController(journal Journal, plan ModelPlan) (ModelController, error) {
	if _, ok := PictureOfferNamed(PyTorch, plan.ID); !ok {
		return ModelController{}, errors.New("unknown PyTorch picture model plan")
	}
	home, err := CurrentHome()
	if err != nil {
		return ModelController{}, err
	}
	if home.Isolated {
		return ModelController{}, errIsolatedProvider
	}
	c := ModelController{Plan: &plan, JournalPath: PictureModelJournal(journal, plan),
		OperationLock: pyTorchOperationLock(journal),
		StageDir:      pyTorchModelStage(home), ProviderRoot: filepath.Join(home.Data, "OA", "p", "pt"), Transfer: PublicTransfer{},
		Guard: func(ctx context.Context) error { _, _, _, err := ownedPyTorch(ctx, journal); return err },
		pictureStorePrepare: func(ctx context.Context, state ModelState) error {
			if err := checkPyTorchConfigureFiles(ctx, plan, state, pyTorchModelStage(home)); err != nil {
				return err
			}
			program, err := installedPictureStoreProgram()
			if err != nil {
				return err
			}
			return registerPictureStoreAt(ctx, journal, home, program, func(page fwire.DeclarationListV2, setup State) error {
				return checkPyTorchConfigureRegistration(page, setup, state.ProviderConfigured)
			})
		},
		StageModel: func(ctx context.Context, _, _ string, _ map[string]string, _ func(int64, int64) error) error {
			// The registration follows the set of placed models and the person's default.
			return reconcilePyTorchRegistration(ctx, journal, pictureStoreWait)
		},
		Probe: func(ctx context.Context, _ string) (bool, error) {
			if ready, err := pyTorchReadyForModel(ctx, journal, plan.Model, true); !ready || err != nil {
				return false, err
			}
			store, err := installedPictureStoreDeclaration(home)
			if err != nil {
				return false, err
			}
			registry, err := setupEngineRegistry(ctx)
			if err != nil {
				return false, err
			}
			_, err = checkCurrentPictureStore(ctx, registry, store)
			return err == nil, err
		},
		Selected: func(ctx context.Context) (bool, error) { return pyTorchReadyForModel(ctx, journal, plan.Model, false) },
		Refresh:  func(ctx context.Context) error { return reconcilePyTorchRegistration(ctx, journal, 0) }}
	return c, nil
}

// pyTorchOperationLock is the one provider operation lock of the PyTorch
// engine's picture models: the record beside the full-precision Klein's
// journal, model-pytorch.json, which held it before the offers.
func pyTorchOperationLock(journal Journal) string {
	return filepath.Join(filepath.Dir(journal.Path), "model-pytorch.json.provider-op")
}

// PyTorchEngineChecked is the PyTorch engine's live check for the setup
// step's Ready: the engine's own `engine check` of the set its registration
// serves, then the registry's listing of that registration.
func PyTorchEngineChecked(ctx context.Context, journal Journal) (bool, error) {
	return pyTorchReady(ctx, journal, true)
}

// PyTorchEngineRegistered is the cheap reading of the PyTorch engine for an
// offer: the journal's installed engine and the registry's listing of its
// registration, without running the engine's own check.
func PyTorchEngineRegistered(ctx context.Context, journal Journal) (bool, error) {
	return pyTorchReady(ctx, journal, false)
}

func pyTorchReady(ctx context.Context, journal Journal, verify bool) (bool, error) {
	return pyTorchReadyForModel(ctx, journal, "", verify)
}

func pyTorchReadyForModel(ctx context.Context, journal Journal, model string, verify bool) (bool, error) {
	state, err := journal.Load(ctx)
	if err != nil {
		return false, err
	}
	a, err := journal.ComponentArtifact(state, "pytorch-engine")
	if err != nil || state.ApprovedPlanID != state.Plan.ID || !planHasPyTorch(state.Plan) || state.Effects["pytorch-engine"].Phase != Installed || state.Effects["pytorch-engine"].Removing {
		return false, nil
	}
	_, root, providerState, _, err := pyTorchFolders(a)
	if err != nil {
		return false, err
	}
	if err := pyTorchRootMatches(state.Effects["pytorch-engine"], root); err != nil {
		return false, nil
	}
	declaration, ok := state.EngineDeclarations[PyTorch]
	if !ok {
		return false, nil
	}
	served, err := pyTorchDeclarationSets(declaration, a)
	if err != nil || len(served) == 0 || model != "" && !slices.Contains(served, model) {
		return false, err
	}
	expected, err := expectedPyTorchDeclaration(a, served)
	if err != nil {
		return false, err
	}
	if verify {
		if _, _, _, err := ownedPyTorch(ctx, journal); err != nil {
			return false, err
		}
		for _, set := range served {
			if err := pyTorchCLI(ctx, "engine", "check", "--set", set, "--root", root, "--state", providerState); err != nil {
				return false, err
			}
		}
	}
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return false, err
	}
	page, err := registry.Declarations(ctx)
	if err != nil {
		return false, err
	}
	if page.Outcome != fwire.DeclarationListOutcomePage || page.Revision == "" {
		return false, nil
	}
	for _, row := range page.Declarations {
		if row.State.Declaration.Name == expected.Declaration.Name {
			actual := fwire.DeclarationWithExtensions{Declaration: row.State.Declaration, SupportedExtensions: row.SupportedExtensions}
			return sameEngineDeclaration(actual, expected) && (row.State.Readiness == fwire.DeclarationReadinessIdle || row.State.Readiness == fwire.DeclarationReadinessReady), nil
		}
	}
	return false, nil
}
