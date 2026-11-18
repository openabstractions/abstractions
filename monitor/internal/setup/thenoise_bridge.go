package setup

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	"os"
	"os/exec"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	"path/filepath"
	"slices"
	"strings"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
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
		return errors.New("the existing engine declaration has no Setup journal ownership; it was preserved")
	}
	for _, row := range page.Declarations {
		if row.State.Declaration.Name == declaration.Declaration.Name && registrationReady(row.State.Readiness) {
			return nil
		}
	}
	return errCheckedEngineOff
}

func cpuPictureRuntime() starterPictureRecipe {
	return starterPictureRecipe{
		engine: TheNoise, plan: func(Journal) ModelPlan { return TheNoiseModelPlan() }, fixedController: cachedPictureController,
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
	return listedReady(ctx, expected)
}
