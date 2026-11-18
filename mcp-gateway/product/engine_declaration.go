package product

import (
	"context"
	"path/filepath"
	"strings"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	engine "github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// EngineDeclaration is the declaration an engine package with its own
// provider program registers, written from its catalog manifest and its installed offers: the
// program its installer places in tools, the manifest's argument words, its
// served contracts, and every offer as <modality>:<model>. A device build
// leases card:0. A package with no provider program or no catalog manifest
// has none. The models are the installed package's own offers, else the
// catalogue's copy while it is not installed yet.
func EngineDeclaration(ctx context.Context, id, tools string) (fwire.Declaration, bool) {
	installer, ok := engineInstallers[id]
	manifest, found := CatalogEnginePackage(id)
	if !ok || installer.Program == "" || !found {
		return fwire.Declaration{}, false
	}
	var arguments []string
	for _, group := range manifest.Arguments {
		for _, word := range group.Words {
			arguments = append(arguments, string(word))
		}
	}
	var models, resources []string
	profiles := map[string]bool{}
	for _, build := range manifest.Builds {
		if build.Backend != engine.EngineBackendCPU {
			resources = append(resources, "card:0")
			break
		}
	}
	for _, offer := range SetupOffers(ctx, id) {
		for _, modality := range offer.Modalities {
			models = append(models, string(modality)+":"+offer.Model)
			if !profiles[string(modality)] {
				profiles[string(modality)] = true
				resources = append(resources, "profile:"+string(modality))
			}
		}
	}
	contracts := make([]string, len(manifest.Serves))
	for i, serves := range manifest.Serves {
		contracts[i] = string(serves)
	}
	return fwire.Declaration{Name: manifest.Name, Program: filepath.Join(tools, installer.Program), Arguments: arguments,
		Endpoint: manifest.Name, Transport: fwire.DeclarationTransportNative, Contracts: contracts,
		Resources: resources, Models: models, Activation: fwire.ActivationOnDemand, Role: fwire.DeclarationRoleProvider}, true
}

// EngineDeclarationModels are the image sets a declaration lists by
// image:<model>, in its order.
func EngineDeclarationModels(declaration fwire.Declaration, modality string) []string {
	var out []string
	for _, model := range declaration.Models {
		if name, ok := strings.CutPrefix(model, modality+":"); ok {
			out = append(out, name)
		}
	}
	return out
}
