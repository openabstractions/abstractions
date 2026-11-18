//go:build !windows

package main

import "context"

func holdDeclarationJoinHost(context.Context, string, string) (activationImageHold, applicationV3Source, error) {
	return nil, applicationV3Source{}, errApplicationManifestUnsupported
}

func holdPanelAdopterImages(context.Context, applicationV3ManifestFile) (activationImageHold, error) {
	return nil, errApplicationManifestUnsupported
}

func (*applicationDirectory) holdCatalogueBinding(context.Context, string, applicationAgentImage, string, catalogueHostRecord) (*catalogueBindingHold, error) {
	return nil, errApplicationManifestUnsupported
}

// runtimeUnsigned: only a Windows runtime proves its own signer, and no
// other platform keeps a compiled preview box.
func runtimeUnsigned(context.Context) (bool, error) { return false, errApplicationManifestUnsupported }
