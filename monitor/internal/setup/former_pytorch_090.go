package setup

import (
	"os"
	"path/filepath"
	"slices"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Recognition of the records 0.9.0 and the 0.9.1 previews wrote for the
// PyTorch package. Setup reads them and writes none of them anew. They stay
// until updates from 0.9.0 and the 0.9.1 previews are no longer offered.

// recordedStageFolders are the model folders, by install identity, that
// Setup staged sets in: the name of the first picture model it offered.
var recordedStageFolders = map[string]string{"pt": "flux2-klein-4b"}

// recordedStarterJournals are the starter journals, by engine, that hold
// the recommended offer's approvals.
var recordedStarterJournals = map[AppID]string{PyTorch: "model-pytorch-compact.json"}

// pyTorchResource is the card a recorded PyTorch launch leases.
const pyTorchResource = "card:0"

// pyTorchSets090 is the most sets a recorded declaration names.
const pyTorchSets090 = 2

// pyTorchDeclaration090 is the declaration 0.9.0 and the previews wrote for
// sets: every folder and set on pytorchd's line.
func pyTorchDeclaration090(inputs, root, state, program, runtimeProgram string, sets []string) fwire.DeclarationWithExtensions {
	arguments := []string{"serve", "--endpoint", "{endpoint}", "--runtime-program", runtimeProgram,
		"--root", root, "--source", filepath.Join(inputs, "source", "infer"), "--state", state}
	var models []string
	for _, set := range sets {
		arguments = append(arguments, "--image-model", set)
		models = append(models, "image:"+set)
	}
	arguments = append(arguments, "--resource", pyTorchResource)
	return fwire.DeclarationWithExtensions{Declaration: fwire.Declaration{Name: product.Diffusers, Program: program,
		Arguments: arguments,
		Endpoint:  product.Diffusers, Transport: fwire.DeclarationTransportNative,
		Contracts: []string{"abstraction.inference/image@1", "abstraction.storage/content-reader@1", "abstraction.storage/content-writer@1"},
		Resources: []string{pyTorchResource, "profile:image"}, Models: models,
		Activation: fwire.ActivationOnDemand, Role: fwire.DeclarationRoleProvider}, SupportedExtensions: []fwire.DeclarationExtension{}}
}

// recordedPyTorchDeclarationAt is pyTorchDeclaration090 at a's folders and the
// programs beside the Panel.
func recordedPyTorchDeclarationAt(rt stagedRuntime, a Artifact, sets []string) (fwire.DeclarationWithExtensions, error) {
	inputs, root, state, err := rt.folders(a)
	if err != nil {
		return fwire.DeclarationWithExtensions{}, err
	}
	return recordedPyTorchDeclarationIn(rt, inputs, root, state, sets)
}

// recordedPyTorchDeclarationIn is pyTorchDeclaration090 at the given folders
// and the programs beside the Panel.
func recordedPyTorchDeclarationIn(rt stagedRuntime, inputs, root, state string, sets []string) (fwire.DeclarationWithExtensions, error) {
	panel, err := os.Executable()
	if err != nil {
		return fwire.DeclarationWithExtensions{}, err
	}
	return pyTorchDeclaration090(inputs, root, state, filepath.Join(filepath.Dir(panel), rt.program), filepath.Join(filepath.Dir(panel), "openabstractions.exe"), sets), nil
}

// recordedDeclarationSets are the sets a recorded PyTorch declaration of
// Setup's own names with --image-model, one or two, or nil. Setup recorded
// it at a's folders or at those of an earlier version of the package.
func recordedDeclarationSets(rt stagedRuntime, declaration fwire.DeclarationWithExtensions, a Artifact) ([]string, error) {
	if rt.identity != "pt" {
		return nil, nil
	}
	var sets []string
	args := declaration.Declaration.Arguments
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--image-model" {
			sets = append(sets, args[i+1])
		}
	}
	if len(sets) == 0 || len(sets) > pyTorchSets090 {
		return nil, nil
	}
	for _, name := range sets {
		if !slices.Contains(rt.imageSets(), name) {
			return nil, nil
		}
	}
	old, err := recordedPyTorchDeclarationAt(rt, a, sets)
	if err != nil {
		return nil, err
	}
	if sameEngineDeclaration(declaration, old) {
		return sets, nil
	}
	inputs, root, state, ok := rt.earlierFolders(declaration, a)
	if !ok {
		return nil, nil
	}
	if old, err = recordedPyTorchDeclarationIn(rt, inputs, root, state, sets); err != nil {
		return nil, err
	}
	if !sameEngineDeclaration(declaration, old) {
		return nil, nil
	}
	return sets, nil
}
