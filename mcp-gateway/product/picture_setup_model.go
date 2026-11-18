package product

import (
	"context"
	"log"
	"slices"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// pictureSetupOffer is the picture offer Setup offers: the first image offer
// of Setup's picture engine (pictureModelsHost) whose resources state the bytes a launch leases.
// An offer that states no lease cannot be held against the memory free for
// models, so Setup's agent question leaves it out.
func pictureSetupOffer(ctx context.Context) (registration.ModelOffer, bool) {
	for _, offer := range SetupOffers(ctx, pictureModelsHost()) {
		if slices.Contains(offer.Modalities, "image") && offer.Resources != nil {
			return offer, true
		}
	}
	log.Printf("picture setup: %s offers no image model that states its resources", pictureModelsHost())
	return registration.ModelOffer{}, false
}

// PictureSetupModel is that offer's model, title and engine, or empty
// strings when the engine offers none. This describes the engine's offers
// and ignores local recipes.
func PictureSetupModel(ctx context.Context) (name, title, engine string) {
	offer, ok := pictureSetupOffer(ctx)
	if !ok {
		return "", "", ""
	}
	title = offer.Title
	if title == "" {
		title = offer.Model
	}
	return offer.Model, title, pictureModelsHost()
}

// PictureSetupNeeds is the picture offer's download, the sum of its files'
// sizes, and the bytes a launch of it leases. A missing offer counts as
// zero.
func PictureSetupNeeds(ctx context.Context) (download, lease int64) {
	offer, ok := pictureSetupOffer(ctx)
	if !ok {
		return 0, 0
	}
	download = OfferSize(offer)
	return download, OfferNeed(offer)
}

// PictureSetupEngine finds the unique engine in that offer by model family
// or display title. Other models and aliases belong to their existing routes.
func PictureSetupEngine(ctx context.Context, model string) (title, engine string, ok bool) {
	name, title, engine := PictureSetupModel(ctx)
	if name != "" && (strings.EqualFold(model, name) || strings.EqualFold(model, title)) {
		return title, engine, true
	}
	return "", "", false
}

// pictureModelsHost is the provider name Setup's picture engine offers its
// models under: its row's models host, else its own provider name.
func pictureModelsHost() string {
	provider := SetupPictureProvider()
	if host := SetupModelsHost(provider); host != "" {
		return host
	}
	return provider
}
