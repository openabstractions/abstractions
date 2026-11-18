package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The picture sets of a staged runtime package. Setup speaks to the
// package's provider program through a fixed protocol:
//
//	models install --set SET --from STAGE --models-root ROOT --state STATE
//	engine check --set SET --root COMPONENT --state STATE
//
// The first records a staged set in the provider, reading every file once;
// the second checks a recorded set against the built runtime.

// stagedEngineRuntime is the staged runtime of the Setup engine engine.
func stagedEngineRuntime(engine AppID) (stagedRuntime, bool) {
	for _, choice := range compiledCatalog().Choices {
		if choice.ID == engine && !choice.Application && len(choice.Components) == 1 {
			return stagedRuntimeOf(choice.Components[0])
		}
	}
	return stagedRuntime{}, false
}

// modelStage is the folder Setup stages the package's sets in, below OA's
// picture model folder; the provider records each set where it lies.
func (rt stagedRuntime) modelStage(home Home) string {
	folder := recordedStageFolders[rt.identity]
	if folder == "" {
		folder = rt.pkg
	}
	return filepath.Join(pictureStoreRoot(home), folder)
}

// imageSets are the package's picture offers, in the package's order.
func (rt stagedRuntime) imageSets() []string {
	var names []string
	for _, offer := range product.SetupOffers(context.Background(), rt.pkg) {
		if slices.Contains(offer.Modalities, "image") {
			names = append(names, offer.Model)
		}
	}
	return names
}

// installedEffect reports whether the journal records the package installed.
func (rt stagedRuntime) installedEffect(state State) bool {
	effect := state.Effects[rt.component]
	return effect.Phase == Installed && !effect.Removing
}

// owned is the approved, installed and Ready package and its root.
func (rt stagedRuntime) owned(ctx context.Context, journal Journal) (State, Artifact, string, error) {
	state, a, root, err := journal.ownedStagedRoot(ctx, rt)
	if err != nil {
		return state, a, root, err
	}
	if !rt.installedEffect(state) {
		return state, a, root, errors.New("the owned " + rt.title + " component has not completed installation")
	}
	ready, err := rt.installedReady(state.Effects[rt.component], root)
	if err != nil || !ready {
		return state, a, "", errors.New("the journal-owned " + rt.title + " component is not Ready at its original identity")
	}
	return state, a, root, nil
}

// installedPackage is the installation Setup's registration follows after
// an upgrade, when this release's catalog may pin another package: the
// approved plan's installed package by a pin this release knows. While
// Setup's registration of it is recorded, an earlier pin the journal holds
// is that installation too, when Setup's own transfer installed it
// (setupInstalledPin). The installed tree must still match its receipt, its
// root and its Ready manifest. It authorizes no install.
func (rt stagedRuntime) installedPackage(ctx context.Context, journal Journal) (State, Artifact, error) {
	state, err := journal.Load(ctx)
	if err != nil {
		return state, Artifact{}, err
	}
	if !rt.installedEffect(state) {
		return state, Artifact{}, errors.New("the owned " + rt.title + " component has not completed installation")
	}
	effect := state.Effects[rt.component]
	a, err := journal.knownInstalledArtifact(state, rt.component)
	if _, recorded := state.EngineDeclarations[rt.engine]; recorded && errors.Is(err, errUnknownInstalledPin) {
		if a, err = activeArtifact(state, rt.component); err == nil {
			err = setupInstalledPin(effect, rt.component, a)
		}
	}
	if err != nil {
		return state, a, fmt.Errorf("Setup's %s installation: %w", rt.title, err)
	}
	inputs, root, _, err := rt.folders(a)
	if err != nil {
		return state, a, err
	}
	if ok, err := archiveInstalled(a, inputs); err != nil || !ok {
		return state, a, errors.New("the journal-owned " + rt.title + " input package changed")
	}
	ready, err := rt.installedReady(effect, root)
	if err != nil || !ready {
		return state, a, errors.New("the journal-owned " + rt.title + " component is not Ready at its original identity")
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

// declaration is the declaration Setup writes for the package installed at
// a: the manifest's line, then the folders Setup installed it in, and every
// offer, with the provider program beside the Panel.
func (rt stagedRuntime) declaration(a Artifact) (fwire.DeclarationWithExtensions, error) {
	inputs, root, state, err := rt.folders(a)
	if err != nil {
		return fwire.DeclarationWithExtensions{}, err
	}
	return rt.declarationAt(inputs, root, state)
}

// declarationAt is the declaration Setup writes for the package installed
// in the folders inputs and root, with the provider state folder state.
func (rt stagedRuntime) declarationAt(inputs, root, state string) (fwire.DeclarationWithExtensions, error) {
	panel, err := os.Executable()
	if err != nil {
		return fwire.DeclarationWithExtensions{}, err
	}
	declaration, ok := product.EngineDeclaration(context.Background(), rt.pkg, filepath.Dir(panel))
	if !ok {
		return fwire.DeclarationWithExtensions{}, errors.New("the " + rt.title + " package has no declaration in the catalog")
	}
	declaration.Arguments = append(declaration.Arguments, stagedFolderWords(inputs, root, state)...)
	return fwire.DeclarationWithExtensions{Declaration: declaration, SupportedExtensions: []fwire.DeclarationExtension{}}, nil
}

// stagedFolderWords name the folders Setup installed a staged runtime in on
// its provider's serve line: the component root, the source folder of its
// inputs and the provider state folder, as Setup's install hands them over.
func stagedFolderWords(inputs, root, state string) []string {
	return []string{"--root", root, "--source", filepath.Join(inputs, "source", "infer"), "--state", state}
}

// declarationCurrent reports whether declaration is the one Setup writes
// now for the package installed at a.
func (rt stagedRuntime) declarationCurrent(declaration fwire.DeclarationWithExtensions, a Artifact) bool {
	current, err := rt.declaration(a)
	return err == nil && sameEngineDeclaration(declaration, current)
}

// declarationEarlier reports whether declaration is the one Setup wrote for
// another installed version of the package: the current form at that
// version's folders beside a's, with a's state folder. A package update
// leaves it serving until Setup's upkeep rewrites it.
func (rt stagedRuntime) declarationEarlier(declaration fwire.DeclarationWithExtensions, a Artifact) bool {
	inputs, root, state, ok := rt.earlierFolders(declaration, a)
	if !ok {
		return false
	}
	earlier, err := rt.declarationAt(inputs, root, state)
	return err == nil && sameEngineDeclaration(declaration, earlier)
}

// earlierFolders are the folders of the other installed package version
// that declaration's --root names, with a's state folder. ok is false for a
// line that names a's own version or no version folder beside it.
func (rt stagedRuntime) earlierFolders(declaration fwire.DeclarationWithExtensions, a Artifact) (string, string, string, bool) {
	inputs, root, state, err := rt.folders(a)
	if err != nil {
		return "", "", "", false
	}
	args := declaration.Declaration.Arguments
	at := slices.Index(args, "--root")
	if at < 0 || at+1 >= len(args) {
		return "", "", "", false
	}
	other := filepath.Clean(args[at+1])
	versions := filepath.Dir(filepath.Dir(root))
	if filepath.Base(other) != filepath.Base(root) || !samePrivatePath(filepath.Dir(filepath.Dir(other)), versions) || samePrivatePath(other, root) {
		return "", "", "", false
	}
	return filepath.Join(filepath.Dir(other), filepath.Base(inputs)), other, state, true
}

// declarationListsOffers reports a declaration of Setup's current form,
// which lists every offer: the one for a, or one for an earlier version.
func (rt stagedRuntime) declarationListsOffers(declaration fwire.DeclarationWithExtensions, a Artifact) bool {
	return rt.declarationCurrent(declaration, a) || rt.declarationEarlier(declaration, a)
}

// declarationSets are the image sets a registered declaration lists when
// it is Setup's own for a, or nil: Setup's current form or a recorded form
// (recordedDeclarationSets).
func (rt stagedRuntime) declarationSets(declaration fwire.DeclarationWithExtensions, a Artifact) ([]string, error) {
	if rt.declarationListsOffers(declaration, a) {
		return product.EngineDeclarationModels(declaration.Declaration, "image"), nil
	}
	return recordedDeclarationSets(rt, declaration, a)
}

func (rt stagedRuntime) recordedSets(declaration fwire.DeclarationWithExtensions, a Artifact) ([]string, error) {
	sets, err := rt.declarationSets(declaration, a)
	if err != nil {
		return nil, err
	}
	if len(sets) == 0 {
		return nil, errSetupRegistrationUnrecognized
	}
	return sets, nil
}

// servedSet is the set a recorded declaration of Setup's own serves first,
// or "". The declaration Setup writes now lists every offer and prefers none.
func (rt stagedRuntime) servedSet(ctx context.Context, journal Journal) (string, error) {
	state, err := journal.Load(ctx)
	if err != nil {
		return "", err
	}
	declaration, ok := state.EngineDeclarations[rt.engine]
	if !ok {
		return "", nil
	}
	a, err := journal.ComponentArtifact(state, rt.component)
	if err != nil {
		return "", err
	}
	if rt.declarationListsOffers(declaration, a) {
		return "", nil
	}
	sets, err := rt.declarationSets(declaration, a)
	if err != nil || len(sets) == 0 {
		return "", err
	}
	return sets[0], nil
}

// setsInstallArgs records the staged set in the provider. The job service
// hard-links each verified download into the stage (JOB-A17), so the staged
// file's other name lies in the runtime's job store; the provider admits
// that store among OA's own roots when it protects the set folder.
func setsInstallArgs(model, models, state string) []string {
	return []string{"models", "install", "--set", model, "--from", models, "--models-root", filepath.Dir(models),
		"--state", state}
}

func (rt stagedRuntime) checkConfigureFiles(ctx context.Context, plan ModelPlan, state ModelState, models string) error {
	for _, asset := range plan.Assets {
		effect := state.Effects[asset.ID]
		if effect.Phase != Verified || effect.Shared || !samePrivatePath(effect.StagedPath, asset.reviewedStagePath(models)) {
			return fmt.Errorf("%s model file %s differs from its fixed verified stage", rt.title, asset.Path)
		}
		if err := checkModelStage(ctx, effect.StagedPath, asset.Download); err != nil {
			return fmt.Errorf("check %s model file %s: %w", rt.title, asset.Path, err)
		}
	}
	return nil
}

// pictureStoreWait bounds how long a preparation waits for the storage
// inventory to read OA's picture store before replacing a registration.
var pictureStoreWait = 2 * time.Minute

var errSetupRegistrationUnrecognized = errors.New("Setup's saved engine registration is unrecognized")

// checkConfigureRegistration uses Configure's store snapshot. First setup
// and files-only choices allow an absent declaration if Setup has no saved
// declaration to protect.
func (rt stagedRuntime) checkConfigureRegistration(page fwire.DeclarationListV2, state State, requireRecorded bool) error {
	prior, recorded := state.EngineDeclarations[rt.engine]
	if !recorded && !requireRecorded {
		row, err := registryRow(page, rt.provider)
		if err != nil || row == nil {
			return err
		}
	}
	pending := state.Replacement
	if pending != nil {
		// Only a valid saved attempt lets its exact new row pass in place
		// of the recorded one.
		a, err := activeArtifact(state, rt.component)
		if err != nil {
			return fmt.Errorf("%s: %w", rt.title, err)
		}
		home, err := CurrentHome()
		if err != nil {
			return err
		}
		u, err := rt.upkeep(a, home)
		if err != nil {
			return err
		}
		if err := u.validReplacement(state, *pending); err != nil {
			return err
		}
	}
	err := rt.diagnoseListed(page, state, prior)
	if pending != nil && errors.Is(err, errForeignDeclaration) {
		return rt.diagnoseListed(page, state, pending.Next)
	}
	return err
}

func (rt stagedRuntime) diagnoseListed(page fwire.DeclarationListV2, state State, recorded fwire.DeclarationWithExtensions) error {
	home, err := CurrentHome()
	if err != nil {
		return err
	}
	a, err := activeArtifact(state, rt.component)
	if err != nil {
		return fmt.Errorf("%s: %w", rt.title, err)
	}
	u, err := rt.upkeep(a, home)
	if err != nil {
		return err
	}
	if err := u.require(page, recorded); err != nil {
		return err
	}
	_, err = rt.recordedSets(recorded, a)
	return err
}

// reconcile keeps Setup's registration of the package. With no recorded
// registration and a set installed, it declares the one Setup writes now.
// A recorded registration of Setup's own, in any form, stays as it is at
// start; a set install (install) replaces a recorded form that leaves an
// installed set out with the current one, once. A replacement is one edit,
// made only once the storage inventory has read OA's picture store, waiting
// up to wait for it: the router never hides a model the registration
// listed. Each installed set is proved once per package (proveSets).
func (rt stagedRuntime) reconcile(ctx context.Context, journal Journal, wait time.Duration, install bool) error {
	owned, a, err := rt.installedPackage(ctx, journal)
	if err != nil {
		return err
	}
	home, err := CurrentHome()
	if err != nil {
		return err
	}
	u, err := rt.upkeep(a, home)
	if err != nil {
		return err
	}
	readStore := func(ctx context.Context, registry engineRegistry) (fwire.DeclarationListV2, error) {
		store, err := installedPictureStoreDeclaration(home)
		if err != nil {
			return fwire.DeclarationListV2{}, err
		}
		return waitPictureStoreRead(ctx, registry, store, wait)
	}
	if owned.Replacement != nil {
		return u.settleReplacement(ctx, journal, owned, readStore, errPictureStoreInventory)
	}
	prior, recorded := owned.EngineDeclarations[rt.engine]
	var served []string
	if recorded && !rt.declarationListsOffers(prior, a) {
		served, _ = rt.declarationSets(prior, a)
	}
	held := rt.heldSets(ctx, owned, a, rt.imageSets(), served, false)
	if len(held) == 0 {
		if recorded {
			page, err := readPictureSetupDeclarations(ctx)
			if err != nil {
				return err
			}
			return rt.diagnoseListed(page, owned, prior)
		}
		return nil
	}
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return err
	}
	if !recorded {
		if _, found, err := registryDeclaration(ctx, registry, u.next); err != nil {
			return err
		} else if found {
			return errForeignDeclaration
		}
		if _, err := readStore(ctx, registry); err != nil {
			return err
		}
		if err := rt.proveSets(ctx, journal, a, held); err != nil {
			return err
		}
		return registerSetupEngine(ctx, journal, owned, u)
	}
	if served, err = rt.recordedSets(prior, a); err != nil {
		return err
	}
	// A changed row is never adopted without Setup's exact saved attempt.
	page, found, err := registryDeclaration(ctx, registry, prior)
	if err != nil {
		return err
	} else if !found {
		return errEngineRegistrationMissing
	}
	if err := u.require(page, prior); err != nil {
		return err
	}
	// Setup's line for an earlier installed version moves to the current
	// version's folders; any other recorded line moves only with a set
	// install that it leaves out.
	earlier := rt.declarationEarlier(prior, a)
	if sameEngineDeclaration(prior, u.next) || !earlier && (!install || servesAll(served, held)) {
		return nil
	}
	if _, err := readStore(ctx, registry); err != nil {
		return err
	}
	if err := rt.proveSets(ctx, journal, a, held); err != nil {
		return err
	}
	return u.replace(ctx, journal, registry, owned.Plan.ID, prior)
}

// upkeep is Setup's registration upkeep of the package at a: the current
// declaration, kept in place, with recorded forms recognised as Setup's
// own, written only once OA's picture store is read.
func (rt stagedRuntime) upkeep(a Artifact, home Home) (engineUpkeep, error) {
	next, err := rt.declaration(a)
	if err != nil {
		return engineUpkeep{}, err
	}
	return engineUpkeep{engine: rt.engine, title: rt.title, next: next, inPlace: true,
		owns: func(d fwire.DeclarationWithExtensions) bool {
			sets, err := rt.declarationSets(d, a)
			return err == nil && len(sets) != 0 && (len(sets) != 2 || sets[0] != sets[1])
		},
		beforeWrite: func(ctx context.Context, registry engineRegistry, revision string) error {
			store, err := installedPictureStoreDeclaration(home)
			if err != nil {
				return err
			}
			return confirmPictureStoreForWrite(ctx, registry, store, revision)
		}}, nil
}

// proveSets records each set in the provider where its files lie (models
// install), which reads every file once. A set proved for the current
// package digest and still held is not read again, nor is a held set whose
// plain files the runtime freed because OA's model store holds them as
// packages. A model store that cannot be read keeps earlier proofs. The
// proof runs under a wake lease naming why.
func (rt stagedRuntime) proveSets(ctx context.Context, journal Journal, a Artifact, sets []string) error {
	_, _, state, err := rt.folders(a)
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
		slog.Warn("{pkg} sets: model store unreadable, keeping earlier proofs: {cause}", "component", "setup", "pkg", rt.pkg, "cause", storeErr)
		held = nil
		for _, name := range sets {
			if current.SetsProved[name] == a.SHA256 {
				held = append(held, name)
			}
		}
	}
	var todo []string
	for _, name := range sets {
		if !slices.Contains(rt.imageSets(), name) {
			return errors.New("no reviewed " + rt.title + " set is named " + name)
		}
		proven := slices.Contains(held, name)
		if proven && (current.SetsProved[name] == a.SHA256 || !slices.Contains(onDisk, name)) {
			continue
		}
		// models install is idempotent over held files: it records where
		// they lie and copies nothing.
		todo = append(todo, name)
	}
	if len(todo) == 0 {
		return nil
	}
	if release, err := pictureWake("proving the picture model files for the " + rt.title + " engine"); err == nil {
		defer release()
	}
	models := rt.modelStage(home)
	for _, name := range todo {
		if err := rt.run(ctx, setsInstallArgs(name, models, state)...); err != nil {
			return err
		}
		if err := journal.recordSetProved(ctx, name, a.SHA256); err != nil {
			return err
		}
	}
	return nil
}

// recordSetProved records set as proved for the package digest pkg.
func (j Journal) recordSetProved(ctx context.Context, set, pkg string) error {
	return cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if state.SetsProved == nil {
			state.SetsProved = map[string]string{}
		}
		state.SetsProved[set] = pkg
		return json.Marshal(state)
	})
}

// servesAll reports whether served lists every held set: a recorded
// registration that does stays as it is.
func servesAll(served, held []string) bool {
	for _, set := range held {
		if !slices.Contains(served, set) {
			return false
		}
	}
	return true
}

// heldSets are the sets of sets whose files are installed. A model store
// Setup cannot read counts the sets whose files lie on disk, the sets
// served, and with proved the sets proved for the package a.
func (rt stagedRuntime) heldSets(ctx context.Context, state State, a Artifact, sets, served []string, proved bool) []string {
	home, err := CurrentHome()
	if err != nil {
		return nil
	}
	installed, err := pictureSetsInstalled(ctx, home)
	if err != nil {
		// Fail open: a set whose files are packages stays held.
		slog.Warn("the {pkg} sets count by their files: {cause}", "component", "setup", "pkg", rt.pkg, "cause", err)
		installed = append(pictureSetsOnDisk(home), served...)
		for set, pkg := range state.SetsProved {
			if proved && pkg == a.SHA256 {
				installed = append(installed, set)
			}
		}
	}
	var out []string
	for _, set := range sets {
		if slices.Contains(installed, set) {
			out = append(out, set)
		}
	}
	return out
}

// ready reports the package ready for model ("" any set): approved and
// installed at its recorded root, a recorded registration of Setup's own
// serving the set, and the registry listing it ready. With verify the
// provider's own engine check runs for every served set.
func (rt stagedRuntime) ready(ctx context.Context, journal Journal, model string, verify bool) (bool, error) {
	state, err := journal.Load(ctx)
	if err != nil {
		return false, err
	}
	a, err := journal.ComponentArtifact(state, rt.component)
	_, planned := planComponent(state.Plan, rt.component)
	if err != nil || state.ApprovedPlanID != state.Plan.ID || !planned || !rt.installedEffect(state) {
		return false, nil
	}
	_, root, providerState, err := rt.folders(a)
	if err != nil {
		return false, err
	}
	if err := stagedRootMatches(state.Effects[rt.component], root); err != nil {
		return false, nil
	}
	declaration, ok := state.EngineDeclarations[rt.engine]
	if !ok {
		return false, nil
	}
	served, err := rt.declarationSets(declaration, a)
	if err != nil {
		return false, err
	}
	if rt.declarationListsOffers(declaration, a) {
		// The current registration lists every offer; a set serves once
		// its files are installed.
		served = rt.heldSets(ctx, state, a, served, nil, true)
	}
	if len(served) == 0 || model != "" && !slices.Contains(served, model) {
		return false, nil
	}
	if verify {
		if _, _, _, err := rt.owned(ctx, journal); err != nil {
			return false, err
		}
		for _, set := range served {
			if err := rt.run(ctx, "engine", "check", "--set", set, "--root", root, "--state", providerState); err != nil {
				return false, err
			}
		}
	}
	return listedReady(ctx, declaration)
}

// stagedPictureRecipe is the picture recipe of a staged runtime engine
// whose sets are separate offers.
func stagedPictureRecipe(engine AppID) starterPictureRecipe {
	return starterPictureRecipe{
		engine: engine, plan: recommendedOfferPlan(engine), fixedController: livePictureController,
		standalone: true, accountDefault: true,
		fixedFactory: func(journal Journal) (ModelController, error) {
			return ServedPictureController(context.Background(), journal, engine)
		},
		servedModel: func(ctx context.Context, journal Journal) (string, error) {
			return ServedPictureSet(ctx, journal, engine)
		},
		starterJournal: recordedStarterJournals[engine], starterOfferJournal: true,
		reviewedLayout: true,
		catalog: catalogPictureRecipe{packageProof: func(ctx context.Context, journal Journal, state State, declaration fwire.DeclarationWithExtensions, plan ModelPlan) (catalogPicturePackage, error) {
			return stagedPicturePackageProof(ctx, journal, state, declaration, plan, engine)
		}, pictureStore: true},
		extraOffers: otherOfferPlans(engine, nil),
	}
}

func stagedPicturePackageProof(_ context.Context, journal Journal, state State, declaration fwire.DeclarationWithExtensions, plan ModelPlan, engine AppID) (catalogPicturePackage, error) {
	rt, _ := stagedEngineRuntime(engine)
	effect := state.Effects[rt.component]
	artifact, err := journal.ComponentArtifact(state, rt.component)
	if err != nil || !rt.installedEffect(state) {
		return catalogPicturePackage{}, errors.New("The current " + rt.title + " package is unavailable in the approved Setup record.")
	}
	sets, err := rt.declarationSets(declaration, artifact)
	if err != nil || !slices.Contains(sets, plan.Model) {
		return catalogPicturePackage{}, errors.New("The live " + rt.title + " declaration differs from the reviewed engine and model.")
	}
	inputs, root, _, err := rt.folders(artifact)
	if err != nil {
		return catalogPicturePackage{}, errors.New("The current " + rt.title + " package paths could not be checked.")
	}
	receipt, err := ArchiveReceiptMatches(artifact, inputs)
	if err != nil || !receipt {
		return catalogPicturePackage{}, errors.New("The current " + rt.title + " package receipt could not be checked.")
	}
	owned, err := rt.installedReady(effect, root)
	if err != nil || !owned {
		return catalogPicturePackage{}, errors.New("The installed " + rt.title + " component does not match its saved root and sandbox.")
	}
	return catalogPicturePackage{artifact: artifact, rootKey: effect.ComponentRootKey}, nil
}

// ServedPictureSet is the picture set the recorded registration of the
// staged engine serves first, or "" without one.
func ServedPictureSet(ctx context.Context, journal Journal, engine AppID) (string, error) {
	rt, ok := stagedEngineRuntime(engine)
	if !ok {
		return "", nil
	}
	return rt.servedSet(ctx, journal)
}

// ServedPictureController is the controller of the plan the staged engine
// serves: the set its model folder is named after once prepared, else the
// recommended offer, so the recommended files are never fetched beside it
// unasked.
func ServedPictureController(ctx context.Context, journal Journal, engine AppID) (ModelController, error) {
	rt, ok := stagedEngineRuntime(engine)
	if !ok {
		return ModelController{}, errors.New("no staged picture engine " + string(engine))
	}
	if first, ok := PictureOfferPlan(journal, engine, filepath.Base(rt.modelStage(Home{}))); ok {
		prepared, err := PictureModelConfigured(ctx, journal, first)
		if err != nil {
			return ModelController{}, err
		}
		if prepared {
			return StagedPictureController(journal, engine, first)
		}
	}
	return StagedPictureController(journal, engine, recommendedOfferPlan(engine)(journal))
}

// StagedPictureController prepares one picture offer of a staged engine.
// Each is staged in the package's one model folder under the package's
// provider operation lock and recorded in the provider (proveSets).
func StagedPictureController(journal Journal, engine AppID, plan ModelPlan) (ModelController, error) {
	rt, ok := stagedEngineRuntime(engine)
	if !ok {
		return ModelController{}, errors.New("no staged picture engine " + string(engine))
	}
	if _, ok := PictureOfferNamed(journal, engine, plan.ID); !ok {
		return ModelController{}, errors.New("unknown " + rt.title + " picture model plan")
	}
	home, err := CurrentHome()
	if err != nil {
		return ModelController{}, err
	}
	if home.Isolated {
		return ModelController{}, errIsolatedProvider
	}
	stage := rt.modelStage(home)
	return ModelController{Plan: &plan, JournalPath: PictureModelJournal(journal, plan),
		OperationLock: rt.operationLock(journal),
		StageDir:      stage, ProviderRoot: filepath.Join(home.Data, "OA", "p", rt.identity), Transfer: PublicTransfer{},
		Guard: func(ctx context.Context) error { _, _, _, err := rt.owned(ctx, journal); return err },
		pictureStorePrepare: func(ctx context.Context, state ModelState) error {
			if err := rt.checkConfigureFiles(ctx, plan, state, stage); err != nil {
				return err
			}
			program, err := installedPictureStoreProgram()
			if err != nil {
				return err
			}
			return registerPictureStoreAt(ctx, journal, home, program, func(page fwire.DeclarationListV2, setup State) error {
				return rt.checkConfigureRegistration(page, setup, state.ProviderConfigured)
			})
		},
		StageModel: func(ctx context.Context, _, _ string, _ map[string]string, _ func(int64, int64) error) error {
			// A set install writes the current registration once.
			return rt.reconcile(ctx, journal, pictureStoreWait, true)
		},
		Probe: func(ctx context.Context, _ string) (bool, error) {
			if ready, err := rt.ready(ctx, journal, plan.Model, true); !ready || err != nil {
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
		Selected: func(ctx context.Context) (bool, error) { return rt.ready(ctx, journal, plan.Model, false) },
		Refresh:  func(ctx context.Context) error { return rt.reconcile(ctx, journal, 0, false) }}, nil
}

// PictureEngineInstalled reports whether the staged engine's package is
// installed at its recorded root, without requiring a prepared set.
func PictureEngineInstalled(ctx context.Context, journal Journal, engine AppID) bool {
	rt, ok := stagedEngineRuntime(engine)
	if !ok {
		return false
	}
	state, _, _, err := journal.ownedStagedRoot(ctx, rt)
	return err == nil && rt.installedEffect(state)
}

// PictureEngineChecked is the staged engine's live check for the setup
// step's Ready: the provider's engine check of each served set, then the
// registry's listing of its registration.
func PictureEngineChecked(ctx context.Context, journal Journal, engine AppID) (bool, error) {
	rt, ok := stagedEngineRuntime(engine)
	if !ok {
		return false, nil
	}
	return rt.ready(ctx, journal, "", true)
}

// PictureEngineRegistered is the cheap reading of the staged engine: the
// journal's installed package and the registry's listing of its
// registration, without the provider's own check.
func PictureEngineRegistered(ctx context.Context, journal Journal, engine AppID) (bool, error) {
	rt, ok := stagedEngineRuntime(engine)
	if !ok {
		return false, nil
	}
	return rt.ready(ctx, journal, "", false)
}

func stagedTitle(componentTitle string) string {
	if fields := strings.Fields(componentTitle); len(fields) > 0 {
		return fields[0]
	}
	return componentTitle
}
