package llamacpp

import _ "embed"

// builtManifest is manifest/oa-engine.json, the reviewed manifest the
// provider is built with. package/pack.py places the same file in the
// package root.
//
//go:embed manifest/oa-engine.json
var builtManifest []byte

// Manifest answers the reviewed engine manifest built into the provider.
func Manifest() []byte { return builtManifest }
