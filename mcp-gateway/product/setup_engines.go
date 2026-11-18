package product

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"log"
	"slices"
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

// setupEngine is one Setup engine row of setup_engines.json: the package's
// install declaration, its pin component, the provider name its models are
// offered under when that differs, and the captions Setup's plan shows.
type setupEngine struct {
	Component  string `json:"component"`
	ModelsHost string `json:"models_host"`
	// Upstream are the publisher facts of the engine the package runs when
	// the package is the runtime it runs on; Setup shows them in place of
	// the package's own.
	Upstream         *SetupUpstream `json:"upstream,omitempty"`
	ChoiceTitle      string         `json:"choice_title"`
	ComponentTitle   string         `json:"component_title"`
	ModelRequirement string         `json:"model_requirement"`
	Package          string         `json:"-"`
	// The install declaration Setup reads for this engine's package, by
	// the package's install identity (SetupEngineInstall).
	Install EngineInstall `json:"install"`
}

// EngineInstall is how Setup installs one engine package, declared beside
// its Catalog entry. Setup's code reads these fields and names no engine.
type EngineInstall struct {
	// Identity is the package's install_identity.
	Identity string `json:"identity"`
	// Feature is the installed OA engine feature the package needs before
	// any download or install step, by its Setup choice ID.
	Feature string `json:"feature"`
	// Root is the install folder below the account's data folder, a slash
	// path in which {version} is the package version; empty is Setup's
	// default, OpenAbstractions/apps/<identity>/<version>.
	Root string `json:"root"`
	// FolderRule is a closed rule name the install folder must meet:
	// "short-batch-folder" for an engine started through a batch file whose
	// GPU libraries need a short folder. Empty is none.
	FolderRule string `json:"folder_rule"`
	// StagedInstall is a closed handler name for a package whose install
	// runs through its provider after the download is staged:
	// "provider-runtime". Empty is the portable archive handler alone.
	StagedInstall string `json:"staged_install"`
	// ReadinessCheck is a closed check name for a package whose receipt
	// alone does not show it installed: "provider-registration" means
	// Setup counts it installed once its provider's registration is ready.
	// Empty is none.
	ReadinessCheck string `json:"readiness_check"`
	// Selection is a closed word for who holds the engine's package
	// selection and picture models: "provider-selection" means the
	// provider's own setup program (its ProviderComponents program) holds
	// them, and Setup checks, activates and configures the package and
	// stages each picture model through that program. Empty is Setup's own
	// journal alone.
	Selection string `json:"selection"`
	// PictureOffers is a closed word for how Setup presents the engine's
	// picture sets: "separate-toggles" means each offered set is a toggle
	// of its own, a ready one stands without the starter, and the account's
	// picture default follows the set the engine's registration serves.
	// Empty is one starter set with offers staged beside it.
	PictureOffers string `json:"picture_offers"`
}

// The Setup engine rows, by provider name, as the engine packages declare
// them for Setup.
//
//go:embed setup_engines.json
var setupEnginesJSON []byte

var setupEngines = func() map[string]setupEngine {
	var engines map[string]setupEngine
	if err := json.Unmarshal(setupEnginesJSON, &engines); err != nil {
		panic(err)
	}
	return engines
}()

// SetupPictureProvider is the provider of the Setup engine whose package
// installs through its provider after staging ("provider-runtime"), the
// picture engine Setup's plan offers first.
func SetupPictureProvider() string {
	for provider, engine := range setupEngines {
		if engine.Install.StagedInstall == "provider-runtime" {
			return provider
		}
	}
	return ""
}

// SetupUpstream is an adopted engine's publisher, licence and source.
type SetupUpstream struct {
	Publisher string `json:"publisher"`
	License   string `json:"license"`
	Source    string `json:"source"`
}

// SetupUpstreams are the Setup engines' upstream facts by Setup choice ID.
func SetupUpstreams() map[string]SetupUpstream {
	upstreams := map[string]SetupUpstream{}
	for _, engine := range setupEngines {
		if engine.Upstream != nil && engine.Install.Feature != "" {
			upstreams[engine.Install.Feature] = *engine.Upstream
		}
	}
	return upstreams
}

// SetupStagedComponents are the components of the Setup engines whose
// install runs through their provider after the download is staged.
func SetupStagedComponents() []string {
	components := []string{}
	for _, engine := range setupEngines {
		if engine.Install.StagedInstall == "provider-runtime" && engine.Component != "" {
			components = append(components, engine.Component)
		}
	}
	slices.Sort(components)
	return components
}

// SetupModelsHost is the provider name provider's models are offered under
// when its row names one, else empty.
func SetupModelsHost(provider string) string {
	return setupEngines[provider].ModelsHost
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

// SetupEngineComponent reports whether a Setup engine's package carries the
// install pin component id.
func SetupEngineComponent(id string) bool {
	for _, engine := range setupEngines {
		if id != "" && engine.Component == id {
			return true
		}
	}
	return false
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

// SetupSelectionHeld is the provider of the Setup engine whose install
// declaration names the "provider-selection" selection.
func SetupSelectionHeld() (provider string, ok bool) {
	for provider, engine := range setupEngines {
		if engine.Install.Selection == "provider-selection" {
			return provider, true
		}
	}
	return "", false
}

// SetupProgram is the program name of the component that ships provider,
// from the component table.
func SetupProgram(provider string) (string, bool) {
	for _, c := range providerComponents {
		if slices.Contains(c.Names, provider) {
			return c.Program, true
		}
	}
	return "", false
}

// SetupPackageProgram is the program file inside the engine package that
// provider's component runs, from the component table.
func SetupPackageProgram(provider string) (string, bool) {
	for _, c := range providerComponents {
		if slices.Contains(c.Names, provider) && c.PackageProgram != "" {
			return c.PackageProgram, true
		}
	}
	return "", false
}

// SetupFeatureEngine is the provider of the Setup engine whose install
// declaration names feature, the engine's Setup choice ID.
func SetupFeatureEngine(feature string) (provider string, ok bool) {
	for provider, engine := range setupEngines {
		if feature != "" && engine.Install.Feature == feature {
			return provider, true
		}
	}
	return "", false
}

// setupInstallWords are the closed words an EngineInstall may carry, by
// field. A word outside them is refused (TestSetupEnginesUseKnownWords).
var setupInstallWords = map[string][]string{
	"FolderRule":     {"", "short-batch-folder"},
	"StagedInstall":  {"", "provider-runtime"},
	"ReadinessCheck": {"", "provider-registration"},
	"Selection":      {"", "provider-selection"},
	"PictureOffers":  {"", "separate-toggles"},
}

// words are the declaration's closed words by field.
func (in EngineInstall) words() map[string]string {
	return map[string]string{"FolderRule": in.FolderRule, "StagedInstall": in.StagedInstall,
		"ReadinessCheck": in.ReadinessCheck, "Selection": in.Selection, "PictureOffers": in.PictureOffers}
}

// SetupFeatureInstall is the install declaration of the Setup engine whose
// Setup choice ID is feature, or the one whose component id is component
// when feature is empty. A word outside its field's closed words reads as
// empty, which offers nothing beyond Setup's default, and writes a log line.
func SetupFeatureInstall(feature, component string) (EngineInstall, bool) {
	for provider, engine := range setupEngines {
		if feature != "" && engine.Install.Feature == feature || feature == "" && component != "" && engine.Component == component {
			in := engine.Install
			for field, word := range in.words() {
				if !slices.Contains(setupInstallWords[field], word) {
					log.Printf("setup engine %s: unknown %s %q is not offered", provider, field, word)
					clearInstallWord(&in, field)
				}
			}
			return in, true
		}
	}
	return EngineInstall{}, false
}

func clearInstallWord(in *EngineInstall, field string) {
	switch field {
	case "FolderRule":
		in.FolderRule = ""
	case "StagedInstall":
		in.StagedInstall = ""
	case "ReadinessCheck":
		in.ReadinessCheck = ""
	case "Selection":
		in.Selection = ""
	case "PictureOffers":
		in.PictureOffers = ""
	}
}
