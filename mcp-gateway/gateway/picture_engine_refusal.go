package gateway

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"

	inference "github.com/openabstractions/abstraction-inference/go"
)

// pictureDefaultModelKey identifies the model read from the person's picture
// policy. A request that omits a model gets the general missing-engine answer
// only when the installed tools hold no picture engine.
type pictureDefaultModelKey struct{}

func (o *OA) pictureEngineRefusal(ctx context.Context, in JobSubmitInput, reason string) string {
	word := strings.TrimPrefix(reason, "host:")
	if in.Hosting != "local" || profileKind(in.Profile) != "pictures" ||
		(word != "router:not-here" && word != "router:no-host") {
		return ""
	}
	facts := engineFacts()
	missing := o.pictureEngineMissingAt
	if missing == nil {
		missing = facts.PictureEngineMissing
	}
	usesDefault, _ := ctx.Value(pictureDefaultModelKey{}).(bool)
	if usesDefault || in.Model == "" {
		if missing("") {
			return "Pictures need an engine, and none is installed on this computer. Install one on the Set up engines page in OpenAbstractions Panel, then try again."
		}
		return ""
	}
	title, engine, ok := pictureSetupEngine(ctx, in.Model)
	if !ok {
		return ""
	}
	installer, ok := facts.EngineInstallerTitle(engine)
	if !ok || !missing(engine) {
		return ""
	}
	return packageNeededSentence(title, installer)
}

// packageNeededFormat is the one sentence for a model whose engine package
// is not installed here: the model, then the package.
const packageNeededFormat = "%s needs %s, which isn't installed on this computer. Install it on the Set up engines page in OpenAbstractions Panel, then try again."

func packageNeededSentence(model, pkg string) string {
	return fmt.Sprintf(packageNeededFormat, model, pkg)
}

// programMissingSentence names the package a model waits for when its
// provider's program is gone (program:missing:<provider>). The package is
// "OpenAbstractions for <engine title>" for an engine the host's tables
// title. Any other provider is named by its own name, with one log line per
// provider.
func programMissingSentence(word, name string) string {
	provider := strings.TrimPrefix(word, inference.ProgramMissingPrefix)
	title, ok := engineFacts().EngineTitle(provider)
	if !ok || title == "" {
		if _, logged := untitledEngines.LoadOrStore(provider, true); !logged {
			log.Printf("gateway: engine %q has no title; the refusal names it by its provider name", provider)
		}
		return packageNeededSentence(name, provider)
	}
	return packageNeededSentence(name, "OpenAbstractions for "+title)
}

// untitledEngines are the providers whose missing title was logged.
var untitledEngines sync.Map
