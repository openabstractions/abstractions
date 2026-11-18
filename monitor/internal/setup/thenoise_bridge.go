package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	"os"
	"os/exec"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

const theNoiseProviderID = product.TheNoise

// shortBatchFolder refuses an engine folder an engine started through a batch
// file with ROCm kernel libraries cannot use: one off a local drive, longer
// than its package manifest's install folder limit, or holding batch
// characters. It is the "short-batch-folder" install folder rule
// (engineInstall).
func shortBatchFolder(path string) error {
	if err := identity.LocalPath(path); err != nil {
		return err
	}
	manifest, err := enginePackageManifest(theNoiseProviderID)
	if err != nil {
		return err
	}
	if limit := manifestInstallFolderMax(manifest); limit > 0 && supervision.UTF16Len(filepath.Clean(path)) > limit {
		return fmt.Errorf("TheNoise needs an engine folder of at most %d characters; this account's Setup path is too long", limit)
	}
	if strings.ContainsAny(path, `"%!&|<>^`) {
		return errors.New("TheNoise's Setup path contains unsupported batch characters")
	}
	return nil
}

func theNoiseFolders() (root, state, models string, err error) {
	home, err := CurrentHome()
	if err != nil {
		return "", "", "", err
	}
	if home.Isolated {
		return "", "", "", errIsolatedProvider
	}
	root, err = installPath(checkedEngineArtifact())
	return root, filepath.Join(home.Data, "OA", "p", "tn"), filepath.Join(home.Data, "OA", "m", "tn"), err
}

// The installed adapter is the sole CLI target. Browser requests never supply
// a program or arguments. This seam lets ordinary fixtures prove ordering.
var theNoiseCLI = func(ctx context.Context, args ...string) error {
	if err := providerHomeAllowed(); err != nil {
		return err
	}
	status, err := EngineFeatureStatus(TheNoise)
	if err != nil || !status.Installed {
		return errors.New("add the installed TheNoise Image feature first")
	}
	panel, err := os.Executable()
	if err != nil {
		return err
	}
	command := childproc.Hidden(exec.CommandContext(ctx, filepath.Join(filepath.Dir(panel), "thenoise-provider.exe"), args...))
	var failure cappedReply
	command.Stderr, command.Stdout = &failure, &failure
	if err := command.Run(); err != nil {
		return providerFailure("TheNoise", failure.String(), err)
	}
	return nil
}

const (
	checkedSettledReason      = "thenoise:removal-settled"
	checkedOlderSettledReason = "The interrupted removal was stopped; the installed files are intact"
)

func needsReadinessCheck(effect Effect) bool {
	return effect.Removing || effect.Phase == Installed && effect.Reason == checkedOlderSettledReason ||
		effect.Phase == Failed && effect.Reason == checkedSettledReason
}

func checkedNormalInstall(effect Effect) bool {
	return effect.Phase == Installed && !needsReadinessCheck(effect)
}

func checkedReuseRefusal(root string) error {
	return fmt.Errorf("The files in %s can't be safely reused, so nothing was changed.", root)
}

func checkedStepRefusal(a Artifact) error {
	if folder := checkedKeptFolder(a); folder != "" {
		return checkedReuseRefusal(folder)
	}
	return errCheckedEngineOff
}

func checkedKeptFolder(a Artifact) string {
	if a != checkedEngineArtifact() {
		return ""
	}
	root, err := installPath(a)
	if err != nil {
		return ""
	}
	aside := filepath.Join(filepath.Dir(root), "."+filepath.Base(root)+".removing")
	for _, path := range []string{root, aside} {
		hold, err := programfiles.HoldDirectory(path)
		if err == nil {
			//unchecked: read-only path observation for display
			hold.Release()
			return path
		}
	}
	return ""
}

// ownedTheNoise requires the current approved plan and its installed effect.
// A matching personal tree or a marker alone establishes no Setup ownership.
func ownedTheNoise(ctx context.Context, journal Journal) (State, string, error) {
	state, err := journal.Load(ctx)
	if err != nil {
		return State{}, "", err
	}
	if state.Plan.ID == "" || state.ApprovedPlanID != state.Plan.ID || !slices.Contains(state.Plan.Selected, TheNoise) {
		return State{}, "", errors.New("approve the current TheNoise package plan first")
	}
	a, err := journal.ComponentArtifact(state, "thenoise-engine")
	if err != nil || a != checkedEngineArtifact() || !checkedNormalInstall(state.Effects["thenoise-engine"]) {
		return State{}, "", errors.New("Setup has no current journal-owned TheNoise installation")
	}
	root, err := installPath(a)
	if err != nil {
		return State{}, "", err
	}
	if ok, err := archiveInstalled(a, root); err != nil || !ok {
		return State{}, "", errors.New("TheNoise's journal-owned package changed")
	}
	return state, root, nil
}

type engineRegistry interface {
	Declarations(context.Context) (fwire.DeclarationListV2, error)
	Declare(context.Context, string, fwire.DeclarationWithExtensions) (fwire.DeclarationChange, error)
	Withdraw(context.Context, string, string) (fwire.DeclarationChange, error)
	ReplacePinned(context.Context, string, fwire.PinnedDeclaration) (fwire.DeclarationChange, error)
}

var setupEngineRegistry = func(ctx context.Context) (engineRegistry, error) {
	registry, err := discoverRuntime().ResolveRegistryV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return registryV2Adapter{registry}, nil
}

// registryV2Adapter binds each call's context on the generated registry client.
type registryV2Adapter struct{ c *fwire.RegistryV2Client }

func (r registryV2Adapter) Declarations(ctx context.Context) (fwire.DeclarationListV2, error) {
	return r.c.WithContext(ctx).Declarations()
}

func (r registryV2Adapter) Declare(ctx context.Context, revision string, d fwire.DeclarationWithExtensions) (fwire.DeclarationChange, error) {
	return r.c.WithContext(ctx).Declare(revision, d)
}

func (r registryV2Adapter) Withdraw(ctx context.Context, revision, name string) (fwire.DeclarationChange, error) {
	return r.c.WithContext(ctx).Withdraw(revision, name)
}

// Observe waits for a change after cursor until ctx ends, within the
// registry's 30-second limit for one wait.
func (r registryV2Adapter) Observe(ctx context.Context, cursor string) (string, error) {
	var waitMs int64
	if cursor != "" {
		waitMs = registryObserveLimitMs
		if deadline, ok := ctx.Deadline(); ok {
			waitMs = min(waitMs, max(time.Until(deadline).Milliseconds(), 0))
		}
	}
	page, err := r.c.WithContext(ctx).Observe(cursor, waitMs)
	if err == nil && page.Cursor == "" {
		err = fmt.Errorf("engine registry observation answered %v without a cursor", page.Outcome)
	}
	return page.Cursor, err
}

// registryObserveLimitMs is the registry contract's largest Observe wait.
const registryObserveLimitMs = 30000

func (r registryV2Adapter) ReplacePinned(ctx context.Context, revision string, d fwire.PinnedDeclaration) (fwire.DeclarationChange, error) {
	return r.c.WithContext(ctx).ReplacePinned(revision, d)
}

func theNoiseDeclaration(root, state, models, program, runtimeProgram string, extensions []fwire.DeclarationExtension) fwire.DeclarationWithExtensions {
	plan := TheNoiseModelPlan()
	paths := map[string]string{}
	for _, asset := range plan.Assets {
		paths[asset.ID] = asset.digestStagePath(models)
	}
	declaration := fwire.Declaration{Name: theNoiseProviderID, Program: program,
		Arguments: []string{"-endpoint", "{endpoint}", "-runtime", runtimeProgram,
			"-engine-dir", filepath.Join(root, "e"), "-state", state,
			"-store", filepath.Join(state, "content"), "-records", filepath.Join(state, "content.json"),
			"-audit", filepath.Join(state, "audit.jsonl"), "-dit", paths["main"], "-vae", paths["vae"],
			"-text-encoder", paths["encoder"], "-model", plan.Model, "-device", "cpu", "-resource", "memory"},
		Endpoint: theNoiseProviderID, Transport: fwire.DeclarationTransportNative,
		Contracts: []string{"abstraction.inference/image@1", "abstraction.storage/content-reader@1", "abstraction.storage/content-writer@1"},
		Resources: []string{"memory", "profile:image"}, Models: []string{"image:" + plan.Model},
		Activation: fwire.ActivationOnDemand, Role: fwire.DeclarationRoleProvider}
	return fwire.DeclarationWithExtensions{Declaration: declaration, SupportedExtensions: extensions}
}

func (j Journal) saveEngineDeclaration(ctx context.Context, planID string, engine AppID, declaration fwire.DeclarationWithExtensions) error {
	return cas.ChangeLimitContext(ctx, j.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		component := string(engine) + "-engine"
		if engine != TheNoise && engine != PyTorch || state.Plan.ID != planID || state.ApprovedPlanID != planID || state.Effects[component].Phase != Installed || state.Effects[component].Removing {
			return nil, errors.New("approved engine setup changed")
		}
		if err := j.Authorize(state.Plan); err != nil {
			return nil, err
		}
		if state.EngineDeclarations == nil {
			state.EngineDeclarations = map[AppID]fwire.DeclarationWithExtensions{}
		}
		if prior, ok := state.EngineDeclarations[engine]; ok && !reflect.DeepEqual(prior, declaration) {
			return nil, errors.New("existing engine declaration needs explicit recovery")
		}
		state.EngineDeclarations[engine] = declaration
		return json.Marshal(state)
	})
}

// registryProgramMissing is the reason the runtime gives a declaration whose
// program is gone; the Panel shows it as "Program not found".
const registryProgramMissing = "program:missing"

// errRegistryProgramMissing marks a disabled row that is a leftover of a
// deleted program. The runtime disabled it, so it is no person's choice.
var errRegistryProgramMissing = errors.New("the engine's program is missing")

var errForeignDeclaration = errors.New("a different provider declaration owns this name; it was preserved")

func registryDeclaration(ctx context.Context, registry engineRegistry, expected fwire.DeclarationWithExtensions) (fwire.DeclarationListV2, bool, error) {
	page, err := registry.Declarations(ctx)
	if err != nil {
		return page, false, err
	}
	if page.Outcome != fwire.DeclarationListOutcomePage || page.Revision == "" {
		return page, false, errors.New("the provider registry refused its current declarations")
	}
	for _, row := range page.Declarations {
		if row.State.Declaration.Name != expected.Declaration.Name {
			continue
		}
		if row.State.Readiness == fwire.DeclarationReadinessDisabled {
			if row.State.Why == registryProgramMissing {
				// The installation's and a product's declarations are theirs. The
				// runtime lists them disabled with why operator, never program:missing
				// (facade FAC-R7; serve providerFile.disabledReason), so this check
				// is a second guard.
				if row.State.DeclaredBy == "installation" || row.State.DeclaredBy == "product" {
					return page, false, errForeignDeclaration
				}
				return page, false, errRegistryProgramMissing
			}
			return page, false, errors.New("the provider was disabled; Setup preserves that choice")
		}
		actual := fwire.DeclarationWithExtensions{Declaration: row.State.Declaration, SupportedExtensions: row.SupportedExtensions}
		if !sameEngineDeclaration(actual, expected) {
			return page, false, errForeignDeclaration
		}
		return page, true, nil
	}
	return page, false, nil
}

// sameEngineDeclaration is whether a registered declaration is the one
// Setup expects, up to private path spelling and to the wire's empty lists:
// the registry codec omits an empty extension, guarantee, resource or model
// list, so a listed row reads it back as nil where Setup's journal holds [].
func sameEngineDeclaration(actual, expected fwire.DeclarationWithExtensions) bool {
	actual, expected = wireEmptyLists(actual), wireEmptyLists(expected)
	if !samePrivatePath(actual.Declaration.Program, expected.Declaration.Program) {
		return false
	}
	actual.Declaration.Program = expected.Declaration.Program
	actual.Declaration.Arguments = slices.Clone(actual.Declaration.Arguments)
	if len(actual.Declaration.Arguments) != len(expected.Declaration.Arguments) {
		return false
	}
	for i := 1; i < len(actual.Declaration.Arguments); i++ {
		switch expected.Declaration.Arguments[i-1] {
		case "-runtime", "-engine-dir", "-state", "-store", "-records", "-audit", "-dit", "-vae", "-text-encoder", "--runtime-program", "--root", "--source", "--state":
			if !samePrivatePath(actual.Declaration.Arguments[i], expected.Declaration.Arguments[i]) {
				return false
			}
			actual.Declaration.Arguments[i] = expected.Declaration.Arguments[i]
		}
	}
	return reflect.DeepEqual(actual, expected)
}

// wireEmptyLists spells every empty list of d as nil, as a registry row
// decoded from the wire spells it.
func wireEmptyLists(d fwire.DeclarationWithExtensions) fwire.DeclarationWithExtensions {
	empty := func(list []string) []string {
		if len(list) == 0 {
			return nil
		}
		return list
	}
	d.Declaration.Arguments = empty(d.Declaration.Arguments)
	d.Declaration.Contracts = empty(d.Declaration.Contracts)
	d.Declaration.Guarantees = empty(d.Declaration.Guarantees)
	d.Declaration.Resources = empty(d.Declaration.Resources)
	d.Declaration.Models = empty(d.Declaration.Models)
	if len(d.SupportedExtensions) == 0 {
		d.SupportedExtensions = nil
	}
	return d
}

func expectedTheNoiseDeclaration(root string) (fwire.DeclarationWithExtensions, error) {
	_, state, models, err := theNoiseFolders()
	if err != nil {
		return fwire.DeclarationWithExtensions{}, err
	}
	panel, err := os.Executable()
	if err != nil {
		return fwire.DeclarationWithExtensions{}, err
	}
	manifest, err := enginePackageManifest(theNoiseProviderID)
	if err != nil {
		return fwire.DeclarationWithExtensions{}, err
	}
	return theNoiseDeclaration(root, state, models, filepath.Join(filepath.Dir(panel), "thenoise-provider.exe"), filepath.Join(filepath.Dir(panel), "openabstractions.exe"), manifestExtensions(manifest)), nil
}

func configureTheNoise(ctx context.Context, journal Journal, assets []ModelAsset, files map[string]string) error {
	owned, root, err := ownedTheNoise(ctx, journal)
	if err != nil {
		return err
	}
	_, _, models, err := theNoiseFolders()
	if err != nil {
		return err
	}
	for _, asset := range assets {
		path := files[assetRoles[asset.ID]]
		expected := asset.digestStagePath(models)
		if !samePrivatePath(path, expected) {
			return errors.New("TheNoise model input differs from its fixed verified stage")
		}
		if err := checkModelStage(ctx, path, asset.Download); err != nil {
			return err
		}
	}
	return requireTheNoiseRegistration(ctx, owned, root)
}

func requireTheNoiseRegistration(ctx context.Context, owned State, root string) error {
	declaration, err := expectedTheNoiseDeclaration(root)
	if err != nil {
		return err
	}
	// The active exact registration may be read back. A missing row
	// needs a non-replacing engine file check before Setup can register it.
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return err
	}
	page, found, err := registryDeclaration(ctx, registry, declaration)
	if err != nil {
		return err
	}
	if !found {
		return errCheckedEngineOff
	}
	prior, ok := owned.EngineDeclarations[TheNoise]
	if !ok || !sameEngineDeclaration(prior, declaration) {
		return errors.New("the existing provider declaration has no Setup journal ownership; it was preserved")
	}
	for _, row := range page.Declarations {
		if row.State.Declaration.Name == declaration.Declaration.Name && theNoiseRegistrationReady(row.State.Readiness) {
			return nil
		}
	}
	return errCheckedEngineOff
}

// Registration follows the fixed model checks above. A durable exact intent
// permits lost-reply reconciliation; a confirmed no-effect reply clears it.
func registerTheNoise(ctx context.Context, journal Journal, owned State, declaration fwire.DeclarationWithExtensions) error {
	return registerSetupEngine(ctx, journal, owned, TheNoise, declaration)
}

func registerSetupEngine(ctx context.Context, journal Journal, owned State, engine AppID, declaration fwire.DeclarationWithExtensions) error {
	registry, err := setupEngineRegistry(ctx)
	if err != nil {
		return err
	}
	if prior, ok := owned.EngineDeclarations[engine]; ok && !sameEngineDeclaration(prior, declaration) {
		if engine == PyTorch {
			return errors.New("the recorded PyTorch registration requires an exact replacement")
		}
		// Setup's own registration serves other models than it now should:
		// it is withdrawn and declared afresh.
		if err := withdrawSetupEngine(ctx, journal, registry, owned.Plan.ID, engine, prior); err != nil {
			return err
		}
	}
	page, found, err := registryDeclaration(ctx, registry, declaration)
	if errors.Is(err, errRegistryProgramMissing) {
		if engine == PyTorch {
			return err
		}
		// Setup reinstalls the program, so the leftover declaration of the
		// deleted one is withdrawn and declared afresh.
		change, werr := registry.Withdraw(ctx, page.Revision, declaration.Declaration.Name)
		if werr != nil {
			return werr
		}
		// applied with reason disabled kept the declaration: it was never Setup's.
		if change.Outcome != fwire.DeclarationEditOutcomeApplied || change.Reason == "disabled" {
			return errors.New("the registry did not withdraw the provider whose program is missing")
		}
		page, found, err = registryDeclaration(ctx, registry, declaration)
	}
	if err != nil {
		return err
	}
	if found {
		prior, ok := owned.EngineDeclarations[engine]
		if !ok || !sameEngineDeclaration(prior, declaration) {
			return errors.New("the existing provider declaration has no Setup journal ownership; it was preserved")
		}
		return nil
	}
	if _, recorded := owned.EngineDeclarations[engine]; engine == PyTorch && recorded {
		return errPyTorchRegistrationMissing
	}
	if engine == PyTorch {
		home, err := CurrentHome()
		if err != nil {
			return err
		}
		store, err := installedPictureStoreDeclaration(home)
		if err != nil {
			return err
		}
		if err := confirmPictureStoreForWrite(ctx, registry, store, page.Revision); err != nil {
			return err
		}
	}
	if err := journal.saveEngineDeclaration(ctx, owned.Plan.ID, engine, declaration); err != nil {
		return err
	}
	change, err := registry.Declare(ctx, page.Revision, declaration)
	if err != nil {
		return err
	}
	if change.Outcome == fwire.DeclarationEditOutcomeConflict || change.Outcome == fwire.DeclarationEditOutcomeInvalid || change.Outcome == fwire.DeclarationEditOutcomeForbidden {
		if err := cas.ChangeLimitContext(ctx, journal.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
			state, err := decodeState(raw)
			if err != nil {
				return nil, err
			}
			if state.Plan.ID != owned.Plan.ID || !reflect.DeepEqual(state.EngineDeclarations[engine], declaration) {
				return nil, errors.New("declaration intent changed during refusal recovery")
			}
			delete(state.EngineDeclarations, engine)
			return json.Marshal(state)
		}); err != nil {
			return err
		}
	}
	if change.Outcome != fwire.DeclarationEditOutcomeApplied {
		return errors.New("the registry did not confirm the fixed engine declaration; inspect and reconcile before retry")
	}
	return nil
}

// withdrawSetupEngine withdraws Setup's own recorded declaration prior of
// engine and drops it from the journal, so a changed declaration can be
// declared in its place. A declaration the registry lists differently is
// another owner's and stays.
func withdrawSetupEngine(ctx context.Context, journal Journal, registry engineRegistry, planID string, engine AppID, prior fwire.DeclarationWithExtensions) error {
	page, found, err := registryDeclaration(ctx, registry, prior)
	if errors.Is(err, errRegistryProgramMissing) {
		found, err = true, nil
	}
	if err != nil {
		return err
	}
	if found {
		change, err := registry.Withdraw(ctx, page.Revision, prior.Declaration.Name)
		if err != nil {
			return err
		}
		if change.Outcome != fwire.DeclarationEditOutcomeApplied || change.Reason == "disabled" {
			return errors.New("the registry did not withdraw Setup's earlier engine declaration; it was preserved")
		}
	}
	return cas.ChangeLimitContext(ctx, journal.Path, maxJournalBytes, func(raw []byte) ([]byte, error) {
		state, err := decodeState(raw)
		if err != nil {
			return nil, err
		}
		if state.Plan.ID != planID || !reflect.DeepEqual(state.EngineDeclarations[engine], prior) {
			return nil, errors.New("declaration intent changed while its registration was replaced")
		}
		delete(state.EngineDeclarations, engine)
		return json.Marshal(state)
	})
}

func cpuPictureRuntime() starterPictureRecipe {
	return starterPictureRecipe{
		engine: TheNoise, plan: TheNoiseModelPlan, fixedController: cachedPictureController,
		fixedFactory: DefaultTheNoiseController,
	}
}

func DefaultTheNoiseController(journal Journal) (ModelController, error) {
	_, state, models, err := theNoiseFolders()
	if err != nil {
		return ModelController{}, err
	}
	plan := TheNoiseModelPlan()
	assets := slices.Clone(plan.Assets)
	return ModelController{Plan: &plan, JournalPath: StarterModelJournal(journal, TheNoise),
		StageDir: models, ProviderRoot: state, Transfer: PublicTransfer{},
		Guard: func(ctx context.Context) error { _, _, err := ownedTheNoise(ctx, journal); return err },
		StageModel: func(ctx context.Context, _ string, _ string, files map[string]string, _ func(int64, int64) error) error {
			return configureTheNoise(ctx, journal, assets, files)
		},
		configurePreflight: func(ctx context.Context) error {
			owned, root, err := ownedTheNoise(ctx, journal)
			if err != nil {
				return err
			}
			return requireTheNoiseRegistration(ctx, owned, root)
		},
		Probe: func(ctx context.Context, _ string) (bool, error) {
			owned, root, err := ownedTheNoise(ctx, journal)
			if err != nil {
				return false, err
			}
			declaration, ok := owned.EngineDeclarations[TheNoise]
			if !ok {
				return false, nil
			}
			expected, err := expectedTheNoiseDeclaration(root)
			if err != nil || !sameEngineDeclaration(declaration, expected) {
				return false, errors.New("the journal's engine binding differs from its reviewed paths")
			}
			for _, asset := range plan.Assets {
				if err := checkModelStage(ctx, asset.digestStagePath(models), asset.Download); err != nil {
					return false, err
				}
			}
			registry, err := setupEngineRegistry(ctx)
			if err != nil {
				return false, err
			}
			_, found, err := registryDeclaration(ctx, registry, declaration)
			if errors.Is(err, errRegistryProgramMissing) {
				return false, nil
			}
			return found, err
		}, Selected: func(ctx context.Context) (bool, error) { return theNoiseReady(ctx, journal) }}, nil
}

// Readiness reads current intent and registry identity, without hashing the
// engine/model bytes or starting a provider on a status poll.
func theNoiseReady(ctx context.Context, journal Journal) (bool, error) {
	state, err := journal.Load(ctx)
	if err != nil {
		return false, err
	}
	return checkedEngineReadyAt(ctx, journal, state)
}

func checkedEngineReadyAt(ctx context.Context, journal Journal, state State) (bool, error) {
	if state.Plan.ID == "" || state.ApprovedPlanID != state.Plan.ID || !slices.Contains(state.Plan.Selected, TheNoise) {
		return false, nil
	}
	a, err := journal.ComponentArtifact(state, "thenoise-engine")
	if err != nil || a != checkedEngineArtifact() || !checkedNormalInstall(state.Effects["thenoise-engine"]) {
		return false, nil
	}
	root, err := installPath(a)
	if err != nil {
		return false, err
	}
	return checkedRegistrationAt(ctx, state, root)
}

func checkedRegistrationAt(ctx context.Context, state State, root string) (bool, error) {
	expected, err := expectedTheNoiseDeclaration(root)
	if err != nil {
		return false, err
	}
	if owned, ok := state.EngineDeclarations[TheNoise]; !ok || !sameEngineDeclaration(owned, expected) {
		return false, nil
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
		if row.State.Declaration.Name != expected.Declaration.Name {
			continue
		}
		actual := fwire.DeclarationWithExtensions{Declaration: row.State.Declaration, SupportedExtensions: row.SupportedExtensions}
		return sameEngineDeclaration(actual, expected) && theNoiseRegistrationReady(row.State.Readiness), nil
	}
	return false, nil
}

func theNoiseRegistrationReady(readiness fwire.DeclarationReadiness) bool {
	return readiness == fwire.DeclarationReadinessIdle || readiness == fwire.DeclarationReadinessReady
}
