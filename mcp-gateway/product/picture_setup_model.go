package product

import (
	"strings"

	torch "github.com/openabstractions/abstraction-provider-pytorch/go/torch"
)

// PictureSetupModel is the gateway's reviewed model offer and its single
// Setup engine. This describes the built-in offer and ignores local recipes.
func PictureSetupModel() (name, title, engine string) {
	return torch.ZImageTurboTorch.Name, "Z-Image-Turbo", DiffusersModelsHost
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
