// Command engine-template-provider is the provider of the engine template's
// package. It serves the package root it sits in: the engine build in the
// root's windows-x64-cpu folder, started under the manifest built into it.
package main

import (
	"github.com/openabstractions/abstraction-provider-modelhost/go/modelserver"
	enginetemplate "github.com/openabstractions/engine-template-provider"
)

func main() {
	modelserver.Main(modelserver.Package{
		// The engine name its folders in the account carry.
		Engine: "engine-template",
		// The manifest the package was built with.
		Manifest: enginetemplate.Manifest(),
	})
}
