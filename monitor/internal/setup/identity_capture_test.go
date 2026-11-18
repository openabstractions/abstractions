package setup

// planIdentities are the gfx1151 catalogue's identities at 4d40a3a4f
// (TestPlanIdentitiesSurviveWordingChanges): plan IDs, whole saved plans,
// and the picture, coding and starter model-plan IDs. The plan identities
// changed once with the catalogue's content on 2026-11-11, when the OA build
// of ComfyUI lost its PyTorch link and its pin (owner: OA builds no ComfyUI);
// the model-plan IDs did not. They changed again when Setup's ComfyUI
// choice left for the list of things to add.
var planIdentities = map[string]string{
	"[pytorch]":                      "f9d7f8cb92e3abd90417459936030f28a30f37de119279caacf0b5199decc3fa",
	"[thenoise]":                     "3fcb8746afed070ac004b413754e16805c6358e3040b6acd031e9cb9cae18278",
	"[pytorch thenoise]":             "617c05e5876d8a02416192ec20082369e387a17adf6c48d28a3105c8d5544cf3",
	"saved [pytorch]":                "d63d1e6682ae051005c5d9e0c136b3b6a7f8e08c13d454e45ea4a9e0c46e4c17",
	"saved [thenoise]":               "be1372ec48b3b51e8ef41eaaf0081fec21f8684b77a2e3977fe1833b0b93d766",
	"saved [pytorch thenoise]":       "154674e3cc64569882cc23f7356da16bfd2965a8fd49252131c3c4de4d379699",
	"FLUX.2 Klein 4B compact":        "fb55c30b3a2033b9d15f2c3b892110684189c0381cd33110532dc585736ef707",
	"FLUX.2 Klein 4B full precision": "efce852a5085946e4eb4d4f61e520b81e5dbb3bef8c5d3d042f39bb89e572553",
	"Z-Image-Turbo":                  "abe1df7d66d0f02cd06db171475efa8a2b2ac5627ae3910b5e350e8da3d049a5",
	"coding":                         "678865df96616504052636db39d95b3e8e2819ab39f55ce9ba192824e5fe238b",
	"lemonade starter":               "11e0b867586694b78900ab8ecba79f824b8370e7dd096a3fa71e1bf107ed5aeb",
	"thenoise starter":               "055c5c156bb3f1610b956b33357c78a0eac86945ecbb29778562bab8f4836a11",
}
