package setup

import (
	"context"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The PyTorch package's names the tests start from, bound to the general
// staged runtime code.

const pyTorchComponent = "pytorch-engine"

const pyTorchProviderID = product.Diffusers

// pyTorchCLI replaces the PyTorch provider program run; nil runs it.
var pyTorchCLI func(context.Context, ...string) error

func init() {
	stagedRuntimeCLIs[pyTorchComponent] = func(ctx context.Context, args ...string) error {
		if pyTorchCLI != nil {
			return pyTorchCLI(ctx, args...)
		}
		return pyTorchRuntime().runProgram(ctx, args...)
	}
}

func pyTorchRuntime() stagedRuntime {
	rt, _ := stagedRuntimeOf(pyTorchComponent)
	return rt
}

func pyTorchFolders(a Artifact) (inputs, component, state, models string, err error) {
	inputs, component, state, err = pyTorchRuntime().folders(a)
	if err != nil {
		return "", "", "", "", err
	}
	home, err := CurrentHome()
	if err != nil {
		return "", "", "", "", err
	}
	return inputs, component, state, pyTorchModelStage(home), nil
}

func pyTorchModelStage(home Home) string { return pyTorchRuntime().modelStage(home) }

func pyTorchImageSets() []string { return pyTorchRuntime().imageSets() }

func pyTorchDeclaration090At(a Artifact, sets []string) (fwire.DeclarationWithExtensions, error) {
	return recordedPyTorchDeclarationAt(pyTorchRuntime(), a, sets)
}

func expectedPyTorchDeclaration(a Artifact) (fwire.DeclarationWithExtensions, error) {
	return pyTorchRuntime().declaration(a)
}

func pyTorchModelsInstallArgs(model, models, state string) []string {
	return setsInstallArgs(model, models, state)
}

func checkPyTorchConfigureFiles(ctx context.Context, plan ModelPlan, state ModelState, models string) error {
	return pyTorchRuntime().checkConfigureFiles(ctx, plan, state, models)
}

var errPyTorchRegistrationUnrecognized = errSetupRegistrationUnrecognized

func ownedPyTorch(ctx context.Context, journal Journal) (State, Artifact, string, error) {
	return pyTorchRuntime().owned(ctx, journal)
}

func PyTorchEngineInstalled(ctx context.Context, journal Journal) bool {
	return PictureEngineInstalled(ctx, journal, PyTorch)
}

func reconcilePyTorchRegistration(ctx context.Context, journal Journal, wait time.Duration, install bool) error {
	return pyTorchRuntime().reconcile(ctx, journal, wait, install)
}

func pyTorchReady(ctx context.Context, journal Journal, verify bool) (bool, error) {
	return pyTorchRuntime().ready(ctx, journal, "", verify)
}

func pyTorchReadyForModel(ctx context.Context, journal Journal, model string, verify bool) (bool, error) {
	return pyTorchRuntime().ready(ctx, journal, model, verify)
}

func pyTorchOperationLock(journal Journal) string { return pyTorchRuntime().operationLock(journal) }

func DefaultPyTorchController(journal Journal) (ModelController, error) {
	return StagedPictureController(journal, PyTorch, recommendedOfferPlan(PyTorch)(journal))
}

func DefaultPyTorchChoiceController(journal Journal, plan ModelPlan) (ModelController, error) {
	return StagedPictureController(journal, PyTorch, plan)
}

const pyTorchStageFolder = "flux2-klein-4b"
