package product

import (
	"bytes"
	_ "embed"
	"encoding/json"
)

// The archive rows carry the release's reviewed portable package and the
// historical CPU archive. Setup tests compare them with the provider pins
// and install history. Neither provider selection nor the review is mutable.
//
//go:embed setup_engine_packages.json
var setupEnginePackageJSON []byte

//go:embed setup_install_pins.json
var setupInstallPinsJSON []byte

// SetupInstallPins returns a copy of the exact prior Setup package pins.
func SetupInstallPins() []byte {
	return bytes.Clone(setupInstallPinsJSON)
}

var setupEnginePackages = func() map[string]json.RawMessage {
	var packages map[string]json.RawMessage
	if err := json.Unmarshal(setupEnginePackageJSON, &packages); err != nil {
		panic(err)
	}
	return packages
}()

type setupEngine struct {
	Component        string
	ChoiceTitle      string
	ComponentTitle   string
	ModelRequirement string
	Package          string
	// The install declaration Setup reads for this engine's package, by
	// the package's install identity (SetupEngineInstall).
	Install EngineInstall
}

// EngineInstall is how Setup installs one engine package, declared beside
// its Catalog entry. Setup's code reads these fields and names no engine.
type EngineInstall struct {
	// Identity is the package's install_identity.
	Identity string
	// Feature is the installed OA engine feature the package needs before
	// any download or install step, by its Setup choice ID.
	Feature string
	// Root is the install folder below the account's data folder, a slash
	// path in which {version} is the package version; empty is Setup's
	// default, OpenAbstractions/apps/<identity>/<version>.
	Root string
	// FolderRule is a closed rule name the install folder must meet:
	// "short-batch-folder" for an engine started through a batch file whose
	// GPU libraries need a short folder. Empty is none.
	FolderRule string
	// StagedInstall is a closed handler name for a package whose install
	// runs through its provider after the download is staged:
	// "provider-runtime". Empty is the portable archive handler alone.
	StagedInstall string
	// ReadinessCheck is a closed check name for a package whose receipt
	// alone does not show it installed: "provider-registration" means
	// Setup counts it installed once its provider's registration is ready.
	// Empty is none.
	ReadinessCheck string
}

var setupEngines = map[string]setupEngine{
	Lemonade: {
		Install:          EngineInstall{Identity: "lemonade", Feature: "lemonade"},
		Component:        "lemonade-engine",
		ChoiceTitle:      "Lemonade (OA build)",
		ComponentTitle:   "Lemonade (OA build)",
		ModelRequirement: "Download and verify an image model, then configure Lemonade for local pictures",
	},
	TheNoise: {
		Install:          EngineInstall{Identity: "tn", Feature: "thenoise", Root: "OA/e/tn/{version}", FolderRule: "short-batch-folder", ReadinessCheck: "provider-registration"},
		Component:        "thenoise-engine",
		ChoiceTitle:      "Run TheNoise pictures locally (CPU)",
		ComponentTitle:   "TheNoise local image engine (processor)",
		ModelRequirement: "Review the separate picture model and configure TheNoise for CPU pictures",
	},
	Diffusers: {
		Install:          EngineInstall{Identity: "pt", Feature: "pytorch", Root: "OA/e/pt/{version}/i", StagedInstall: "provider-runtime"},
		Component:        "pytorch-engine",
		ChoiceTitle:      "Run PyTorch pictures locally (Strix Halo)",
		ComponentTitle:   "PyTorch 2.11.0 with ROCm 7.13.0 and CPython 3.12.10 (Windows x64, gfx1151)",
		ModelRequirement: "Review the separate picture model and configure PyTorch on Strix Halo",
	},
}

// SetupEngine returns the compiled captions and release package declaration
// for the Setup choice associated with a known provider. The captions include
// historical plan identity. Setup validates package and model compatibility.
func SetupEngine(provider string) (spec setupEngine) {
	spec = setupEngines[provider]
	spec.Package = string(setupEnginePackages[provider])
	return spec
}

// SetupEngineInstall is the install declaration of the engine package whose
// install_identity is identity, if a Setup engine declares one.
func SetupEngineInstall(identity string) (EngineInstall, bool) {
	for _, engine := range setupEngines {
		if identity != "" && engine.Install.Identity == identity {
			return engine.Install, true
		}
	}
	return EngineInstall{}, false
}

// SetupReadinessChecked is the provider of the Setup engine whose install
// declaration names the "provider-registration" readiness check.
func SetupReadinessChecked() (provider string, ok bool) {
	for provider, engine := range setupEngines {
		if engine.Install.ReadinessCheck == "provider-registration" {
			return provider, true
		}
	}
	return "", false
}
