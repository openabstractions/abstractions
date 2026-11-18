package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-storage/go/digest"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

const (
	BF16ModelID                = "user.LocalApprovedKlein"
	bf16Revision               = "5f526678002e43af5551dadb73ce2e8c91b43afe"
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
	// EngineArgs are the engine arguments the plan's model is hosted with,
	// from the chat package's reviewed list. They change no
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

const pictureBackendAssetID = "backend"

// ApprovedBF16Plan is the starter picture plan. Its file labels, licence page
// and engine backend come from the picture package's recorded identity of
// BF16ModelID, which keeps the plan ID earlier releases recorded.
func ApprovedBF16Plan() ModelPlan {
	spec, identity, ok := recordedPictureSpec(BF16ModelID)
	if !ok || len(identity.Assets) != 1 || identity.Assets[0].ID != pictureBackendAssetID {
		slog.Info("the starter picture offer {b_f16_model_i_d} has no recorded identity with its backend", "component", "setup", "b_f16_model_i_d", BF16ModelID)
		return ModelPlan{}
	}
	m, ok := reviewedPictureModel(spec)
	if !ok || m.files[0].revision != bf16Revision {
		return ModelPlan{}
	}
	backend := identity.Assets[0]
	assets := []ModelAsset{backend}
	for _, file := range m.files {
		stage, ok := strings.CutPrefix(file.path, "split_files/")
		if !ok || file.repository != m.files[0].repository || file.revision != bf16Revision {
			return ModelPlan{}
		}
		assets = append(assets, m.asset(file, stage))
	}
	plan := ModelPlan{Model: BF16ModelID, Repository: m.files[0].repository, Revision: bf16Revision,
		Licenses: []string{m.license.Name, backend.License}, Assets: assets}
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
// package's models.json, as the catalog carries it: its title, licence name
// and pinned files.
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
		license: pictureLicense{Name: declared.License, URL: offer.licenseURL, Text: offer.licenseText}}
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

// pictureOfferSpec is the identity an earlier release recorded for one
// picture offer: its ID, the label of each file by role, its model card, its
// licence page and one sentence on its licence. The package's models.json
// records it under recorded_identities.
type pictureOfferSpec struct {
	id                              string
	labels                          [3]string
	source, licenseText, licenseURL string
}

// recordedPictureIdentity is one recorded_identities member of the picture
// package's models.json.
type recordedPictureIdentity struct {
	Source      string            `json:"source"`
	LicenseText string            `json:"license_text"`
	LicenseURL  string            `json:"license_url"`
	Labels      map[string]string `json:"labels"`
	// Assets are the files beside the model's own that the recorded plan
	// downloads, such as the starter plan's engine backend.
	Assets []ModelAsset `json:"assets"`
}

// recordedPictureSpec reads the recorded identity of the picture package's
// offer model.
func recordedPictureSpec(model string) (pictureOfferSpec, recordedPictureIdentity, bool) {
	raw, ok := product.CatalogRecordedIdentities(string(ModelPlan{}.PictureEngine()))[model]
	if !ok {
		return pictureOfferSpec{}, recordedPictureIdentity{}, false
	}
	var identity recordedPictureIdentity
	if err := json.Unmarshal(raw, &identity); err != nil {
		slog.Warn("the recorded identity of the picture offer {model} cannot be read: {cause}", "component", "setup", "model", model, "cause", err)
		return pictureOfferSpec{}, recordedPictureIdentity{}, false
	}
	spec := pictureOfferSpec{id: model, source: identity.Source, licenseText: identity.LicenseText, licenseURL: identity.LicenseURL}
	for i, role := range [3]string{"main", "text_encoder", "vae"} {
		spec.labels[i] = identity.Labels[role]
	}
	return spec, identity, true
}

// pictureOffers are the picture package's image offers other than the
// starter that carry a recorded identity, in its models.json order. An
// offer whose identity cannot be read is left out with one log line.
func pictureOffers() []pictureOfferSpec {
	var out []pictureOfferSpec
	for _, offer := range catalogImageOffers(string(ModelPlan{}.PictureEngine())) {
		if offer.Model == BF16ModelID {
			continue
		}
		if spec, _, ok := recordedPictureSpec(offer.Model); ok {
			out = append(out, spec)
		}
	}
	return out
}

// PictureModelChoices are the reviewed plans of the picture models offered
// beside the starter model, for Setup to show with their sizes and licences.
// Each runs on the starter plan's engine backend. Setup offers
// them once the starter model is prepared and stages each through the
// provider's model add verb.
func PictureModelChoices() []ModelPlan {
	offers := pictureOffers()
	plans := make([]ModelPlan, 0, len(offers))
	for _, offer := range offers {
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

// codingModels are the chat offers of the default chat package, the
// recommended one first, each with the identity earlier releases recorded
// for it. An offer without a recorded identity, or whose one file is no
// pinned Hugging Face snapshot, is left out with one log line.
func codingModels() []codingModel {
	pkg, ok := DefaultEnginePackage(ModalityChat)
	if !ok {
		return nil
	}
	var out []codingModel
	for _, offer := range pkg.OffersOf(ModalityChat) {
		m, ok := pkg.codingModel(offer)
		if !ok {
			slog.Warn("the chat offer {model} of {pkg} is left out: it has no recorded identity or no single pinned file", "component", "setup", "model", offer.Model, "pkg", pkg.Name)
			continue
		}
		out = append(out, m)
	}
	return out
}

// codingModel is one single-file chat offer with its recorded identity.
type codingModel struct {
	model, title, repo, revision, file, sha256, licenseText, licenseURL, source string
	licenses                                                                    []string
	size                                                                        int64
}

// CodingModelPlan is the recommended coding model.
func CodingModelPlan() ModelPlan {
	models := codingModels()
	if len(models) == 0 {
		return ModelPlan{}
	}
	return codingPlan(models[0], "Recommended coding model")
}

// OtherCodingModelPlans are the catalogue's other coding models, in catalogue
// order. Setup finds a copy of each already on this PC.
func OtherCodingModelPlans() []ModelPlan {
	var out []ModelPlan
	models := codingModels()
	if len(models) == 0 {
		return nil
	}
	for _, m := range models[1:] {
		out = append(out, codingPlan(m, "Coding model"))
	}
	return out
}

// CodingModelPlanByID is the coding plan id names as a release recommended it:
// the current one, or an earlier release's.
// An upgraded account's answer names its plan, and Setup reads that model's
// file and hosting from it.
func CodingModelPlanByID(id string) (ModelPlan, bool) {
	for _, m := range codingModels() {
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
	license := ""
	if len(m.licenses) > 0 {
		license = m.licenses[0]
	}
	p := ModelPlan{Model: m.model, Name: name, Repository: m.repo, Revision: m.revision,
		Source: m.source, LicenseText: m.licenseText,
		Licenses: m.licenses, DownloadBytes: m.size, PeakBytes: m.size + bf16DiskHeadroom,
		Assets: []ModelAsset{{ID: "coding", Role: "coding", Path: m.file, License: license, LicenseURL: m.licenseURL,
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
