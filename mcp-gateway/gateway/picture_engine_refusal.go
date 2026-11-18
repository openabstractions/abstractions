package gateway

import (
	"context"
	"fmt"
	"strings"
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
	title, engine, ok := pictureSetupEngine(in.Model)
	if !ok {
		return ""
	}
	installer, ok := facts.EngineInstallerTitle(engine)
	if !ok || !missing(engine) {
		return ""
	}
	return fmt.Sprintf("%s needs %s, which isn't installed on this computer. Install it on the Set up engines page in OpenAbstractions Panel, then try again.",
		title, installer)
}
