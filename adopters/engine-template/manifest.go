// Package enginetemplate holds what the engine template's provider is built
// with: the package's engine manifest.
package enginetemplate

import _ "embed"

// builtManifest is manifest/oa-engine.json. pack.py pins the engine's files
// in it before it builds the provider and places the same file in the
// package root; the provider refuses a root whose file differs.
//
//go:embed manifest/oa-engine.json
var builtManifest []byte

// Manifest answers the engine manifest built into the provider.
func Manifest() []byte { return builtManifest }
