package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-storage/go/digest"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// pyTorchPackage is the PyTorch engine package's engines.tsv id.
const pyTorchPackage = "pytorch"

const (
	BF16ModelID                = "user.LocalApprovedKlein"
	bf16Revision               = "5f526678002e43af5551dadb73ce2e8c91b43afe"
	bf16License                = "Apache-2.0"
	bf16LicenseURL             = "https://www.apache.org/licenses/LICENSE-2.0"
	backendLicense             = "MIT"
	backendLicenseURL          = "https://opensource.org/license/mit"
	backendExpandedBytes int64 = 114122885
	// Leave headroom for private metadata, partial files and other disk use.
	bf16DiskHeadroom = 2 << 30
)

// ModelAsset is a release-reviewed source, never populated from a browser
// request. The provider stages the four resulting verified files privately.
type ModelAsset struct {
	ID         string         `json:"id"`
	Role       string         `json:"role,omitempty"`
	Path       string         `json:"path"`
	License    string         `json:"license"`
	LicenseURL string         `json:"license_url"`
	Download   PinnedDownload `json:"download"`
}

func (a ModelAsset) reviewedStagePath(root string) string {
	return filepath.Join(root, filepath.FromSlash(a.Path))
}

// DigestStageName is the pinned asset's filename in the digest-based stage.
func (a ModelAsset) DigestStageName() string {
	return a.Download.SHA256 + filepath.Ext(a.Path)
}

func (a ModelAsset) digestStagePath(root string) string {
	return filepath.Join(root, a.DigestStageName())
}

// stagePath keeps the declared layout for plans whose loaders use that
// layout. Other plans have always staged by pinned digest and extension.
func (p ModelPlan) stagePath(root string, asset ModelAsset) string {
	recipe, _ := pictureRecipeFor(p.Engine)
	if recipe.reviewedLayout {
		return asset.reviewedStagePath(root)
	}
	return asset.digestStagePath(root)
}

// PyTorchModelPlan is the PyTorch engine's starter picture model: FLUX.2
// Klein 4B from its compact files (8.26 GB), which the engine turns to BF16
// at load and the engine's own loaders read through Setup's model-paths file.
func PyTorchModelPlan() ModelPlan {
	// The name is identity (the plan ID hashes it), never shown; Title is.
	plan := pyTorchModelPlanFor("flux2-klein-4b-compact", "FLUX.2 Klein 4B compact on PyTorch",
		"https://huggingface.co/black-forest-labs/FLUX.2-klein-4b-fp8",
		"Black Forest Labs publishes the FP8 model and Comfy-Org the FP8/NVFP4 Qwen3 4B text encoder, VAE and tokenizer under Apache-2.0. The runtime package and these model files require separate approval.")
	plan.Title = "FLUX.2 Klein 4B compact"
	return plan
}

// PyTorchFullModelPlan is FLUX.2 Klein 4B at full precision (16.13 GB), the
// PyTorch starter model up to 2026-11-09. Its identity and journal are kept,
// so a prepared copy stays prepared.
func PyTorchFullModelPlan() ModelPlan {
	// The name is identity (the plan ID hashes it), never shown; Title is.
	plan := pyTorchModelPlanFor("flux2-klein-4b", "FLUX.2 Klein on PyTorch (Windows x64, Strix Halo)",
		"https://huggingface.co/black-forest-labs/FLUX.2-klein-4B",
		"Black Forest Labs and Qwen publish these model and tokenizer files under Apache-2.0. The runtime package and these model files require separate approval.")
	plan.Title = "FLUX.2 Klein 4B full precision"
	return plan
}

// PyTorchZImageModelPlan is Tongyi-MAI's Z-Image-Turbo, a model the PyTorch
// provider declares in its models.json (batch-2 ruling 2026-12-05 item 5).
func PyTorchZImageModelPlan() ModelPlan {
	// The name is identity (the plan ID hashes it), never shown; Title is.
	plan := pyTorchModelPlanFor("z-image-turbo", "Z-Image-Turbo on PyTorch",
		"https://huggingface.co/Tongyi-MAI/Z-Image-Turbo",
		"Tongyi-MAI publishes Z-Image-Turbo and Comfy-Org its single files under Apache-2.0. The runtime package and these model files require separate approval.")
	plan.Title = "Z-Image-Turbo"
	return plan
}

// pyTorchModelPlanFor projects the PyTorch package's offer of model,
// including the tokenizer files. Runtime inputs are approved in the separate
// package plan. Each file is staged at the path the engine reads it at, below
// split_files/<category> for the engine's loaders, and downloaded from its
// offered source. The plan's repository and revision are those of the
// source of the offer's main weights, its first file. Title is set after the
// identity, so it names the plan without changing a recorded approval.
func pyTorchModelPlanFor(model, name, source, licenseText string) ModelPlan {
	plan := ModelPlan{Engine: PyTorch, Model: model, Name: name, Source: source, Licenses: []string{bf16License}, LicenseText: licenseText}
	offer, ok := catalogOffer(pyTorchPackage, model)
	if !ok {
		return ModelPlan{}
	}
	for i, file := range offer.Files {
		locator := file.Sources[0].Locator
		repo, published, _ := strings.Cut(locator, "/resolve/")
		revision, _, _ := strings.Cut(published, "/")
		if i == 0 {
			plan.Repository, plan.Revision = strings.TrimPrefix(repo, "https://huggingface.co/"), revision
		}
		plan.Assets = append(plan.Assets, ModelAsset{ID: file.Role, Role: file.Role, Path: file.Path,
			License: offer.License, LicenseURL: bf16LicenseURL,
			Download: PinnedDownload{URL: locator,
				SHA256: strings.TrimPrefix(file.Artifact.Digest, "sha256:"), Bytes: file.Artifact.Size, Label: file.Name}})
		plan.DownloadBytes += file.Artifact.Size
	}
	plan.PeakBytes = plan.DownloadBytes + bf16DiskHeadroom
	encoded, _ := json.Marshal(plan)
	id := sha256.Sum256(encoded)
	plan.ID = hex.EncodeToString(id[:])
	return plan
}

// catalogOffer is the catalog's offer of model by the engine package whose
// engines.tsv id is engine.
func catalogOffer(engine, model string) (registration.ModelOffer, bool) {
	for _, offer := range product.CatalogEngineOffers(engine) {
		if offer.Model == model {
			return offer, true
		}
	}
	return registration.ModelOffer{}, false
}

type ModelPlan struct {
	ID    string `json:"id"`
	Model string `json:"model"`
	// Engine binds this review and journal identity to one fixed provider.
	// Empty keeps the existing starter and offered model identities; their
	// engine is PictureEngine's.
	Engine AppID `json:"engine,omitempty"`
	// Name, Source and LicenseText describe an offered model for review: its
	// title, its model card and one sentence on its licence terms. The
	// starter plan leaves them empty, which keeps its ID.
	Name string `json:"name,omitempty"`
	// Title is the short name a toggle shows. It is set after the plan's
	// identity is computed, so it changes no recorded approval.
	Title         string   `json:"title,omitempty"`
	Source        string   `json:"source,omitempty"`
	LicenseText   string   `json:"license_text,omitempty"`
	Repository    string   `json:"repository"`
	Revision      string   `json:"revision"`
	Licenses      []string `json:"licenses"`
	DownloadBytes int64    `json:"download_bytes"`
	// Each download is one file: the job service hard-links its result into
	// the provider's download folder and the provider publishes it by rename
	// (job CONTRACT.md JOB-A17). The backend also expands privately before the
	// archive is freed.
	PeakBytes int64        `json:"peak_bytes"`
	Assets    []ModelAsset `json:"assets"`
	// EngineArgs are the llama-server arguments the plan's model is hosted
	// with, from ModelHost's reviewed list (MODELHOST-L5). They change no
	// download, so they stay out of the plan's identity and journals.
	EngineArgs []string `json:"-"`
}

// DisplayName is the model's name for a person: its offered name, else its
// short title, else its model id.
func (p ModelPlan) DisplayName() string {
	for _, name := range []string{p.Name, p.Title, p.Model} {
		if name != "" {
			return name
		}
	}
	return "Model"
}

// PictureEngine is the engine choice the plan's model is prepared in: its
// Engine, or the starter's for a plan that names none.
func (p ModelPlan) PictureEngine() AppID {
	if p.Engine != "" {
		return p.Engine
	}
	return SelectionEngine
}

// TheNoiseModelPlan reuses the reviewed Klein files. The engine archive is
// approved through the package plan, separately from these model files.
func TheNoiseModelPlan() ModelPlan {
	plan := ApprovedBF16Plan()
	if plan.ID == "" {
		return plan
	}
	plan.ID = ""
	plan.Engine, plan.Model = TheNoise, "flux_klein"
	plan.Name = "FLUX.2 Klein on TheNoise (processor)"
	plan.Assets = plan.Assets[1:]
	plan.Licenses = []string{plan.Assets[0].License}
	plan.DownloadBytes = 0
	for _, asset := range plan.Assets {
		plan.DownloadBytes += asset.Download.Bytes
	}
	plan.PeakBytes = plan.DownloadBytes + bf16DiskHeadroom
	encoded, _ := json.Marshal(plan)
	id := sha256.Sum256(encoded)
	plan.ID = hex.EncodeToString(id[:])
	return plan
}

const pictureBackendAssetID = "backend"

func ApprovedBF16Plan() ModelPlan {
	m, ok := reviewedPictureModel(pictureOfferSpec{id: BF16ModelID, labels: [3]string{"FLUX.2 Klein BF16 main weights", "FLUX.2 Klein text encoder", "FLUX.2 Klein VAE"}})
	if !ok || m.files[0].revision != bf16Revision {
		return ModelPlan{}
	}
	assets := []ModelAsset{
		{ID: pictureBackendAssetID, Path: "sd-master-462d675-bin-win-vulkan-x64.zip", License: backendLicense, LicenseURL: backendLicenseURL, Download: PinnedDownload{URL: "https://github.com/leejet/stable-diffusion.cpp/releases/download/master-843-462d675/sd-master-462d675-bin-win-vulkan-x64.zip", SHA256: "b9248856707de2e125538ede8a7dc71a9d800bba67e469e60881dae2a5a1c0a2", Bytes: 38865230, Label: "Reviewed stable-diffusion.cpp Vulkan backend"}},
	}
	for _, file := range m.files {
		stage, ok := strings.CutPrefix(file.path, "split_files/")
		if !ok || file.repository != m.files[0].repository || file.revision != bf16Revision {
			return ModelPlan{}
		}
		assets = append(assets, m.asset(file, stage))
	}
	plan := ModelPlan{Model: BF16ModelID, Repository: m.files[0].repository, Revision: bf16Revision,
		Licenses: []string{m.license.Name, backendLicense}, Assets: assets}
	for _, asset := range assets {
		plan.DownloadBytes += asset.Download.Bytes
	}
	// Installed model journals name the starter plan's ID, and releases up to
	// 0.3.0 hashed a peak of three download copies into it. The ID hashes that
	// recorded peak, so one asset set keeps one ID; the plan states the peak
	// the disk check uses.
	plan.PeakBytes = 3*plan.DownloadBytes + backendExpandedBytes + bf16DiskHeadroom
	encoded, _ := json.Marshal(plan)
	id := sha256.Sum256(encoded)
	plan.ID = hex.EncodeToString(id[:])
	plan.PeakBytes = plan.DownloadBytes + backendExpandedBytes + bf16DiskHeadroom
	return plan
}

// pictureModelFile is one pinned weight file of an offered picture model.
type pictureModelFile struct {
	id, label, repository, revision, path, sha256 string
	bytes                                         int64
}

// A Setup offer keeps its reviewed model ID, file roles and display labels.
// The installed provider owns the source pins and the exact licence copy.
type pictureModel struct {
	id, name, source string
	license          pictureLicense
	files            []pictureModelFile
}

// pictureLicense is an offered model's licence: its name from the package's
// declaration, the licence page and Setup's one sentence on its terms.
type pictureLicense struct{ Name, URL, Text string }

func (m pictureModel) asset(file pictureModelFile, path string) ModelAsset {
	return ModelAsset{ID: file.id, Path: path, License: m.license.Name, LicenseURL: m.license.URL,
		Download: PinnedDownload{URL: "https://huggingface.co/" + file.repository + "/resolve/" + file.revision + "/" + file.path,
			SHA256: file.sha256, Bytes: file.bytes, Label: file.label}}
}

// reviewedPictureModel reads offer's model from the picture engine
// package's declaration of its offers (models.json, as the catalog carries
// it): its title, licence name and pinned files.
func reviewedPictureModel(offer pictureOfferSpec) (pictureModel, bool) {
	declared, ok := catalogOffer(string(ModelPlan{}.PictureEngine()), offer.id)
	if !ok {
		return pictureModel{}, false
	}
	return declaredPictureModel(offer, declared)
}

// samePackageImageDigest compares two full SHA-256 digests in either case.
func samePackageImageDigest(a, b string) bool {
	if len(a) != sha256.Size*2 || len(b) != sha256.Size*2 {
		return false
	}
	normalized := digest.Normalize(a)
	return normalized != "" && normalized == digest.Normalize(b)
}

func declaredPictureModel(offer pictureOfferSpec, declared registration.ModelOffer) (pictureModel, bool) {
	if declared.Model != offer.id || len(declared.Files) != len(offer.labels) || declared.License == "" {
		return pictureModel{}, false
	}
	roles := [3]string{"main", "text_encoder", "vae"}
	assetIDs := [3]string{"main", "encoder", "vae"}
	m := pictureModel{id: declared.Model, name: declared.Title, source: offer.source,
		license: pictureLicense{Name: declared.License, URL: bf16LicenseURL, Text: offer.licenseText}}
	for i, file := range declared.Files {
		pinned, ok := huggingFaceFile(file)
		if !ok || file.Role != roles[i] {
			return pictureModel{}, false
		}
		pinned.id, pinned.label = assetIDs[i], offer.labels[i]
		m.files = append(m.files, pinned)
	}
	return m, true
}

// huggingFaceFile reads one declared file whose one source is a pinned
// Hugging Face snapshot URL.
func huggingFaceFile(file registration.OfferFile) (pictureModelFile, bool) {
	const hub = "https://huggingface.co/"
	if len(file.Sources) != 1 || file.Sources[0].Scheme != "https" || file.Sources[0].Credential != "" {
		return pictureModelFile{}, false
	}
	locator, onHub := strings.CutPrefix(file.Sources[0].Locator, hub)
	repository, snapshot, hasResolve := strings.Cut(locator, "/resolve/")
	revision, path, hasRevision := strings.Cut(snapshot, "/")
	sum, isSHA256 := strings.CutPrefix(file.Artifact.Digest, "sha256:")
	if !onHub || !hasResolve || !hasRevision || len(revision) != 40 || path == "" || !isSHA256 || len(sum) != 64 || file.Artifact.Size <= 0 {
		return pictureModelFile{}, false
	}
	return pictureModelFile{repository: repository, revision: revision, path: path, sha256: sum, bytes: file.Artifact.Size}, true
}

// pictureOfferSpec is Setup's review of one offered picture model: its ID,
// the label of each file, its model card and one sentence on its licence.
type pictureOfferSpec struct {
	id                  string
	labels              [3]string
	source, licenseText string
}

var zImageOffer = pictureOfferSpec{
	id:          "user.Z-Image-Turbo",
	labels:      [3]string{"Z-Image-Turbo BF16 main weights", "Z-Image-Turbo text encoder", "Z-Image-Turbo VAE"},
	source:      "https://huggingface.co/Tongyi-MAI/Z-Image-Turbo",
	licenseText: "Tongyi-MAI publishes Z-Image-Turbo, Black Forest Labs the FLUX.1 autoencoder and Qwen the Qwen3-4B text encoder, each under the Apache License 2.0; Comfy-Org repackages the three files. The licence permits commercial use, changes and redistribution with the licence and notices kept.",
}

var pictureOffers = []pictureOfferSpec{
	zImageOffer,
	{id: "user.Qwen-Image-2512", labels: [3]string{"Qwen-Image-2512 Q5_0 main weights", "Qwen2.5-VL-7B-Instruct text encoder", "Qwen-Image VAE"},
		source:      "https://huggingface.co/Qwen/Qwen-Image-2512",
		licenseText: "Qwen publishes Qwen-Image-2512, its autoencoder and the Qwen2.5-VL-7B-Instruct text encoder under the Apache License 2.0; Unsloth quantises the model and the encoder to GGUF, and Comfy-Org repackages the autoencoder. The licence permits commercial use, changes and redistribution with the licence and notices kept."},
}

// PictureModelChoices are the reviewed plans of the picture models offered
// beside the starter model, for Setup to show with their sizes and licences.
// Each runs on the starter plan's stable-diffusion.cpp backend. Setup offers
// them once the starter model is prepared and stages each through the
// provider's model add verb.
func PictureModelChoices() []ModelPlan {
	plans := make([]ModelPlan, 0, len(pictureOffers))
	for _, offer := range pictureOffers {
		m, ok := reviewedPictureModel(offer)
		if !ok {
			continue
		}
		plans = append(plans, pictureOfferPlan(m))
	}
	return plans
}

func pictureOfferPlan(m pictureModel) ModelPlan {
	plan := ModelPlan{Model: m.id, Name: m.name, Source: m.source, LicenseText: m.license.Text,
		Repository: m.files[0].repository, Revision: m.files[0].revision, Licenses: []string{m.license.Name}}
	for _, f := range m.files {
		plan.Assets = append(plan.Assets, m.asset(f, f.path))
		plan.DownloadBytes += f.bytes
	}
	plan.PeakBytes = plan.DownloadBytes + bf16DiskHeadroom
	encoded, _ := json.Marshal(plan)
	id := sha256.Sum256(encoded)
	plan.ID = hex.EncodeToString(id[:])
	return plan
}

// codingModel is one single-file coding model the model catalogue
// (abstraction-model service/catalog.json) pins, by its Hugging Face file.
type codingModel struct {
	model, title, repo, revision, file, sha256, licenseText string
	size                                                    int64
}

const qwen4LicenseText = "The publisher's model card and its LICENSE file, the same text as Qwen's own, classify this model as Apache-2.0. Download approval does not approve running it or establish installed performance."

// codingModels are the catalogue's coding model files, the recommended one
// first: Qwen4 35B Q4_K_M. The others are
// the Qwen4 Q6_K quantisation, the Heretic abliterated build of Qwen4, and
// Qwen3.6 35B, the recommended model of 0.9.0. Licence classification is
// source attributed; no license-body digest or installed speed verdict is
// asserted.
var codingModels = []codingModel{
	{model: "Qwen4-35B-A3B", title: "Qwen4 35B", repo: "lmstudio-community/Qwen4-35B-A3B-GGUF", revision: "bfb8d610311d828f233e15a756c7e99210ec1bf2",
		file: "Qwen4-35B-A3B-Q4_K_M.gguf", sha256: "f471cd0986419792f35f7f8459f710490375c91eec7960a3a72bbde8fd50b88b",
		licenseText: qwen4LicenseText, size: 36078191840},
	{model: "Qwen4-35B-A3B-Q6_K", title: "Qwen4 35B", repo: "lmstudio-community/Qwen4-35B-A3B-GGUF", revision: "bfb8d610311d828f233e15a756c7e99210ec1bf2",
		file: "Qwen4-35B-A3B-Q6_K.gguf", sha256: "b860432fed533a378616651e9b5da6d5c675c0de2ab0a6cfebdcf3999c42ce2b",
		licenseText: qwen4LicenseText, size: 51308755424},
	{model: "Qwen4-35B-A3B-Heretic", title: "Qwen4 35B Heretic", repo: "synthetic0x/Qwen4-35B-A3B-Heretic-GGUF", revision: "92d5a6c6dd014ae2b13dfb5a29a1e192dcf483f5",
		file: "Qwen4-35B-A3B-Heretic-Q4_K_M.gguf", sha256: "412000bbbca3f164ba0912a88ee0b6e24758221f40274ca7c73871738c2276d5",
		licenseText: qwen4LicenseText, size: 36007915232},
	{model: "Qwen3.6-35B-A3B", title: "Qwen3.6 35B", repo: "unsloth/Qwen3.6-35B-A3B-MTP-GGUF", revision: "5bc3e238d916f48a861bac2f8a1990a0e9b7e98d",
		file: "Qwen3.6-35B-A3B-UD-Q4_K_XL.gguf", sha256: "55983c5a75a1ab969824077b3bb3de4146e82a9234072b48ad4e8f92ad3fe9f1",
		licenseText: "Retained first-run source records classify this model as Apache-2.0. Download approval does not approve running it or establish installed performance.", size: 22853663008},
}

// CodingModelPlan is the recommended coding model.
func CodingModelPlan() ModelPlan {
	return codingPlan(codingModels[0], "Recommended coding model")
}

// OtherCodingModelPlans are the catalogue's other coding models, in catalogue
// order. Setup finds a copy of each already on this computer.
func OtherCodingModelPlans() []ModelPlan {
	var out []ModelPlan
	for _, m := range codingModels[1:] {
		out = append(out, codingPlan(m, "Coding model"))
	}
	return out
}

// CodingModelPlanByID is the coding plan id names as a release recommended it:
// the current one, or an earlier release's (0.9.0 recommended Qwen3.6 35B).
// An upgraded account's answer names its plan, and Setup reads that model's
// file and hosting from it.
func CodingModelPlanByID(id string) (ModelPlan, bool) {
	for _, m := range codingModels {
		if p := codingPlan(m, "Recommended coding model"); p.ID == id {
			return p, true
		}
	}
	return ModelPlan{}, false
}

// StepModelPlan is the reviewed plan of the model state's answer set up:
// an earlier release's coding plan, or reviewed.
func StepModelPlan(state StepState, reviewed ModelPlan) ModelPlan {
	if p, ok := CodingModelPlanByID(state.ModelPlanID); ok {
		return p
	}
	return reviewed
}

func codingPlan(m codingModel, name string) ModelPlan {
	p := ModelPlan{Model: m.model, Name: name, Repository: m.repo, Revision: m.revision,
		Source: "https://huggingface.co/" + m.repo, LicenseText: m.licenseText,
		Licenses: []string{"Apache-2.0"}, DownloadBytes: m.size, PeakBytes: m.size + bf16DiskHeadroom,
		Assets: []ModelAsset{{ID: "coding", Role: "coding", Path: m.file, License: "Apache-2.0", LicenseURL: bf16LicenseURL,
			Download: PinnedDownload{URL: "https://huggingface.co/" + m.repo + "/resolve/" + m.revision + "/" + m.file,
				SHA256: m.sha256, Bytes: m.size, Label: name}}}}
	encoded, _ := json.Marshal(p)
	sum := sha256.Sum256(encoded)
	p.ID = hex.EncodeToString(sum[:])
	// Set after the identity, as the picture plans' titles are.
	p.Title = m.title
	return p
}

// UpgradeOffer is the recommended coding plan when this account's coding
// model came from an earlier release's plan and the person can switch:
// the step's answer, or for an account the earlier Setup set up, the
// coding-model journal, names that plan. A Not now to this offer hides it;
// a Not now to an earlier recommendation leaves it standing. Work in progress, or a
// recorded reason the recommended model does not fit here, withdraws it.
func UpgradeOffer(state StepState, codingJournal []byte) (ModelPlan, bool) {
	current := CodingModelPlan()
	if state.DeclinedPlanID == current.ID || state.Approved() || state.Kept != "" || state.Ready() && state.Served {
		return ModelPlan{}, false
	}
	earlier := journalPlanID(codingJournal)
	if state.Ready() {
		earlier = state.ModelPlanID
	} else if !journalApproved(codingJournal) {
		return ModelPlan{}, false
	}
	if earlier == "" || earlier == current.ID {
		return ModelPlan{}, false
	}
	if _, ok := CodingModelPlanByID(earlier); !ok {
		return ModelPlan{}, false
	}
	return current, true
}

// journalApproved reports whether a model journal records an approved plan.
func journalApproved(raw []byte) bool {
	var state struct {
		Approved bool `json:"approved"`
	}
	return raw != nil && json.Unmarshal(raw, &state) == nil && state.Approved
}
