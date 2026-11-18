//go:build !windows && !linux

package main

import "github.com/openabstractions/abstractions/serve/internal/oasetup"

import "context"

func holdDeclarationJoinHost(context.Context, string, string) (activationImageHold, applicationV3Source, error) {
	return nil, applicationV3Source{}, oasetup.ErrApplicationManifestUnsupported
}

func holdPanelAdopterImages(context.Context, applicationV3ManifestFile) (activationImageHold, error) {
	return nil, oasetup.ErrApplicationManifestUnsupported
}

func (*applicationDirectory) holdCatalogueBinding(context.Context, string, applicationAgentImage, string, catalogueHostRecord) (*catalogueBindingHold, error) {
	return nil, oasetup.ErrApplicationManifestUnsupported
}
