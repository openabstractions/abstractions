package main

import (
	"strings"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// catalogSetFile is one file of a PyTorch model set as the engine package's
// data states it.
type catalogSetFile struct {
	Role, SHA256 string
	Size         int64
	Locators     []string
}

// catalogSet is one PyTorch model set as the engine package's data states it.
type catalogSet struct {
	Name  string
	Files []catalogSetFile
}

// pyTorchCatalogSet reads the named set from the catalog's PyTorch sets.
func pyTorchCatalogSet(name string) catalogSet {
	for _, set := range product.CatalogEngineSets(pyTorchPackage) {
		if set.Model != name {
			continue
		}
		out := catalogSet{Name: name}
		for _, f := range set.Files {
			out.Files = append(out.Files, catalogSetFile{Role: f.Role, SHA256: strings.TrimPrefix(f.Artifact.Digest, "sha256:"),
				Size: f.Artifact.Size, Locators: []string{f.Path}})
		}
		return out
	}
	panic("the PyTorch catalog has no set " + name)
}

var (
	flux2Klein4BSet        = pyTorchCatalogSet("flux2-klein-4b")
	flux2Klein4BCompactSet = pyTorchCatalogSet("flux2-klein-4b-compact")
	zImageTurboSet         = pyTorchCatalogSet("z-image-turbo")
)
