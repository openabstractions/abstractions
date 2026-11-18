package setup

// planIdentities are the gfx1151 catalogue's identities
// (TestPlanIdentitiesSurviveWordingChanges): plan IDs, whole saved plans,
// and the picture, coding and starter model-plan IDs. The plan identities
// changed once with the catalogue's content on 2026-11-11, when the OA build
// of ComfyUI lost its PyTorch link and its pin (owner: OA builds no ComfyUI);
// the model-plan IDs did not. They changed again when Setup's ComfyUI
// choice left for the list of things to add, and when the processor picture
// choice left the catalogue, when OpenCode's choice and component left
// for OpenCode's own installer, and when titles left the catalogue digest.
var planIdentities = map[string]string{
	"[pytorch]":                      "f0ca4da261ca8840c83da9ebc92a67072d901bd8fe1b1904ff9bac5ac6905ef5",
	"saved [pytorch]":                "9211f4dc4394ae0dd7adcaf5305816a8a46512a1a62d28067f19785d34ab350a",
	"FLUX.2 Klein 4B compact":        "fb55c30b3a2033b9d15f2c3b892110684189c0381cd33110532dc585736ef707",
	"FLUX.2 Klein 4B full precision": "efce852a5085946e4eb4d4f61e520b81e5dbb3bef8c5d3d042f39bb89e572553",
	"Z-Image-Turbo":                  "abe1df7d66d0f02cd06db171475efa8a2b2ac5627ae3910b5e350e8da3d049a5",
	"coding":                         "678865df96616504052636db39d95b3e8e2819ab39f55ce9ba192824e5fe238b",
	"lemonade starter":               "11e0b867586694b78900ab8ecba79f824b8370e7dd096a3fa71e1bf107ed5aeb",
}
