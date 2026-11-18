// Command sdcpp-provider is OpenAbstractions for stable-diffusion.cpp: the
// model server with sd-oa-engine for pictures and sd-server for video. It
// serves the package root it sits in, whose oa-engine.json must equal the
// manifest built into it.
package main

import (
	"github.com/openabstractions/abstraction-provider-modelhost/go/modelserver"
	"github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	sdcpp "github.com/openabstractions/sdcpp-provider"
)

func main() {
	modelserver.Main(modelserver.Package{
		Engine: "stable-diffusion.cpp",
		// The reviewed manifest the package was built with.
		Manifest: sdcpp.Manifest(),
		Picture:  sdcpp.Picture(),
		Video:    sdcpp.Video(),
		// The endpoint states the sd-server binding of a video set it serves.
		Bindings: reviewed.LaunchedEngineBindings,
	})
}
