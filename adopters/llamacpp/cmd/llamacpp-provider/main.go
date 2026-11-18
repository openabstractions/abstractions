// Command llamacpp-provider is OpenAbstractions for llama.cpp: the model
// server with llama-server's words. It serves the package root it sits in,
// whose oa-engine.json must equal the manifest built into it.
package main

import (
	"github.com/openabstractions/abstraction-provider-modelhost/go/modelserver"
	llamacpp "github.com/openabstractions/llamacpp-provider"
)

func main() {
	modelserver.Main(modelserver.Package{
		// How llama-server spells a launch, its option rules and profiles.
		Words: llamacpp.Words(),
		// The account's engine folder is llama.cpp-<release>, where Setup
		// and earlier versions staged the same release.
		Engine: "llama.cpp",
		// The reviewed manifest the package was built with.
		Manifest: llamacpp.Manifest(),
	})
}
