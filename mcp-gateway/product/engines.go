// Package product holds the facts serve and the Panel must state alike: the
// provider names of the engines OpenAbstractions ships or adopts and the
// order those engines are asked and listed in. Each provider module that
// also names its own provider is pinned equal by a test beside its consumer.
package product

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"

	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// The provider names the chat model host declares. Engine titles and
// captions come from the engine packages' own declarations.
const (
	// ModelHost is the chat model host's declaration and router host name.
	ModelHost = "modelhost"
	// ModelHostMedia is the model host's picture server.
	ModelHostMedia = "modelhost-media"
)

// packageTitlePrefix starts the title of every package OA publishes.
const packageTitlePrefix = "OpenAbstractions for "

const imageService = "abstraction.inference/image@1"

// declaredEngine is one engine provider as its package declares it.
type declaredEngine struct {
	title, caption string
	picture        bool
}

// declaredEngines maps each provider an OA engine package declares to its
// title, caption and whether it serves pictures: the chat engine from the
// engine catalogue's default chat package, each catalog engine from its
// package manifest and the title its installer carries.
var declaredEngines = sync.OnceValue(func() map[string]declaredEngine {
	engines := map[string]declaredEngine{}
	if title := defaultPackageTitle("chat"); title != "" {
		engines[ModelHost] = declaredEngine{title: title, caption: serviceCaption([]string{"abstraction.inference/chat@1", "abstraction.inference/embed@1"})}
	} else {
		slog.Warn("product: the engine catalogue names no titled chat package")
	}
	for id, manifest := range enginePackagesCatalog {
		installer, ok := engineInstallers[id]
		title := strings.TrimPrefix(manifest.Title, packageTitlePrefix)
		if ok && installer.Title != "" {
			title = installer.Title
		}
		if title == "" || manifest.Name == "" {
			continue
		}
		engines[manifest.Name] = declaredEngine{title: title, caption: serviceCaption(manifest.Serves), picture: slices.Contains(manifest.Serves, imageService)}
	}
	return engines
})

// defaultPackageTitle is the engine's own name in the title of the engine
// catalogue's package that is the default for modality.
func defaultPackageTitle(modality string) string {
	var document struct {
		Packages []struct {
			Title      string   `json:"title"`
			DefaultFor []string `json:"default_for"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(modelhost.EngineCatalogJSON, &document); err != nil {
		slog.Warn("product: the engine catalogue is unreadable", "error", err)
		return ""
	}
	for _, p := range document.Packages {
		if slices.Contains(p.DefaultFor, modality) {
			return strings.TrimPrefix(p.Title, packageTitlePrefix)
		}
	}
	return ""
}

// serviceWords are the words a caption uses for each inference service.
var serviceWords = []struct{ service, word string }{
	{"abstraction.inference/chat@1", "chat"},
	{"abstraction.inference/embed@1", "embeddings"},
	{imageService, "pictures"},
	{"abstraction.inference/video@1", "video"},
	{"abstraction.inference/transcription@1", "transcription"},
	{"abstraction.inference/speech@1", "speech"},
}

// serviceCaption is a sentence naming the inference services in serves, such
// as "Pictures, transcription and speech".
func serviceCaption(serves []string) string {
	var words []string
	for _, w := range serviceWords {
		if slices.Contains(serves, w.service) {
			words = append(words, w.word)
		}
	}
	if len(words) == 0 {
		return ""
	}
	caption := words[0]
	if len(words) > 1 {
		caption = strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
	}
	return strings.ToUpper(caption[:1]) + caption[1:]
}

// EnginePresentation returns the title and caption an engine package
// declares for provider. The caller determines whether the provider is a
// shipped declaration.
func EnginePresentation(provider string) (title, caption string, ok bool) {
	e, ok := declaredEngines()[provider]
	return e.title, e.caption, ok
}

// EngineTitle is the name a person reads an engine provider by: the title of
// the installed engine package that declares it, else the first engine name
// its registration gives in engineNames, else the title an OA package
// declares for it. It is false for any other provider.
func EngineTitle(provider string, engineNames ...string) (string, bool) {
	if title := installedPackageTitle(provider); title != "" {
		return title, true
	}
	for _, name := range engineNames {
		if name != "" {
			return name, true
		}
	}
	title, _, ok := EnginePresentation(provider)
	return title, ok
}

// EngineName is the engine's own name whatever package is installed. The
// Panel's pages name engines by it. A provider without its own declaration
// reads by its picture engine's, as the pages' labels do (ModelTitles): a
// provider "x" reads as "x-image" does.
func EngineName(provider string) (string, bool) {
	if title, _, ok := EnginePresentation(provider); ok {
		return title, true
	}
	if provider == "" {
		return "", false
	}
	title, _, ok := EnginePresentation(provider + "-image")
	return title, ok
}

// EngineTitles is every declared engine provider's title, keyed by provider
// name.
func EngineTitles() map[string]string {
	titles := map[string]string{}
	for provider, e := range declaredEngines() {
		titles[provider] = e.title
	}
	return titles
}

// EngineRank is a provider's place among the engines as Setup lists them:
// the chat engine first, then the picture engines by the rank of their
// installed package's build for this system (PictureBuildRank), the order
// image@1 asks them. Any other provider ranks after them all.
func EngineRank(provider string) int {
	if provider != "" && provider == ModelHost {
		return 0
	}
	if isPictureEngine(provider) {
		return 1 + installedPictureRank(provider)
	}
	return 2 + rankNoPackageBuild
}
