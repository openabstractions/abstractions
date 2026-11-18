package gateway

import (
	"context"
	"fmt"
	"strings"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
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
	missing := o.pictureEngineMissingAt
	if missing == nil {
		missing = product.PictureEngineMissing
	}
	usesDefault, _ := ctx.Value(pictureDefaultModelKey{}).(bool)
	if usesDefault || in.Model == "" {
		if missing("") {
			return "Pictures need an engine, and none is installed on this computer. Install one from the Catalog in OpenAbstractions Panel, then try again."
		}
		return ""
	}
	title, engine, ok := product.PictureSetupEngine(in.Model)
	if !ok {
		return ""
	}
	installer, ok := product.EngineInstallerOf(engine)
	if !ok || !missing(engine) {
		return ""
	}
	return fmt.Sprintf("%s needs %s, which isn't installed on this computer. Install it from the Catalog in OpenAbstractions Panel, then try again.",
		title, installer.Title)
}
