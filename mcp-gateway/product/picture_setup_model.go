package product

import (
	"log"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// pictureSetupName is the catalog offer of DiffusersModelsHost that Setup
// offers for pictures.
const pictureSetupName = "z-image-turbo"

// PictureSetupModel is the gateway's reviewed model offer and its single
// Setup engine. This describes the built-in offer and ignores local recipes.
func PictureSetupModel() (name, title, engine string) {
	return pictureSetupName, "Z-Image-Turbo", DiffusersModelsHost
}

// PictureSetupNeeds is the picture offer's download, the sum of its files'
// sizes, and the bytes a launch of it leases, from the catalog's offer. A
// missing offer or lease writes a log line and counts as zero.
func PictureSetupNeeds() (download, lease int64) {
	offer, ok := catalogOffer(DiffusersModelsHost, pictureSetupName)
	if !ok {
		log.Printf("picture setup: the catalog has no %s offer of %s", pictureSetupName, DiffusersModelsHost)
		return 0, 0
	}
	for _, f := range offer.Files {
		download += f.Artifact.Size
	}
	if offer.Resources != nil && offer.Resources.Base != nil {
		lease = *offer.Resources.Base
	} else {
		log.Printf("picture setup: the %s offer declares no lease", pictureSetupName)
	}
	return download, lease
}

// catalogOffer is the catalog offer of engine id whose model is name.
func catalogOffer(id, name string) (registration.ModelOffer, bool) {
	for _, offer := range CatalogEngineOffers(id) {
		if offer.Model == name {
			return offer, true
		}
	}
	return registration.ModelOffer{}, false
}

// PictureSetupEngine finds the unique engine in that offer by model family
// or display title. Other models and aliases belong to their existing routes.
func PictureSetupEngine(model string) (title, engine string, ok bool) {
	name, title, engine := PictureSetupModel()
	if strings.EqualFold(model, name) || strings.EqualFold(model, title) {
		return title, engine, true
	}
	return "", "", false
}
