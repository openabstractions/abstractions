package setup

import (
	"path"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// mediaStage is the folder of OA's picture store the model host's picture
// sets are staged in, one folder per set.
const mediaStage = "sd"

// mediaCatalogue is the picture store's catalogue of offer: each file at
// its staged path below the store root with its role, and the offer's model
// made of them.
func mediaCatalogue(offer registration.ModelOffer) ([]storeconfig.PinnedFile, storeconfig.PinnedModel) {
	model := storeconfig.PinnedModel{Name: offer.Model}
	var files []storeconfig.PinnedFile
	for _, f := range offer.Files {
		p := path.Join(mediaStage, offer.Model, f.Name)
		model.Files = append(model.Files, p)
		files = append(files, storeconfig.PinnedFile{Path: p, Size: f.Artifact.Size, SHA256: strings.TrimPrefix(f.Artifact.Digest, "sha256:"), Role: f.Role})
	}
	return files, model
}

// MediaSets are the picture offers of the default video package, whose
// server serves them beside its video.
func MediaSets() []registration.ModelOffer {
	var out []registration.ModelOffer
	for _, offer := range product.DefaultPackageOffers("video") {
		if slices.Contains(offer.Modalities, "image") {
			out = append(out, offer)
		}
	}
	return out
}
