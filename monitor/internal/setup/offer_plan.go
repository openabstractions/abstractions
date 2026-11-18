package setup

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// offerTextsJSON holds the picture-offer texts Setup keeps in the core: the
// captions toggles show, and the plan identities earlier releases recorded.
//
//go:embed offer_texts.json
var offerTextsJSON []byte

// recordedIdentity is the review text and licence page of a plan an earlier
// release approved, as its plan ID hashes them.
type recordedIdentity struct {
	Name        string `json:"name"`
	Source      string `json:"source"`
	LicenseText string `json:"license_text"`
	LicenseURL  string `json:"license_url"`
}

var offerTexts = func() (texts struct {
	Captions   map[string]string           `json:"captions"`
	Identities map[string]recordedIdentity `json:"recorded_identities"`
}) {
	if err := json.Unmarshal(offerTextsJSON, &texts); err != nil {
		slog.Warn("the offer texts could not be read: {cause}", "component", "setup", "cause", err)
	}
	return texts
}()

// offerCaption is the caption of the offer of model, or "" for none.
func offerCaption(model string) string {
	return offerTexts.Captions[model]
}

// catalogOffer is the catalog's offer of model by the engine package whose
// engines.tsv id is engine.
func catalogOffer(engine, model string) (registration.ModelOffer, bool) {
	for _, offer := range product.SetupOffers(context.Background(), engine) {
		if offer.Model == model {
			return offer, true
		}
	}
	return registration.ModelOffer{}, false
}

// catalogImageOffers are the image offers of the engine package engine, in
// the order its models.json lists them; the first is the recommended one.
func catalogImageOffers(engine string) []registration.ModelOffer {
	var offers []registration.ModelOffer
	for _, offer := range product.SetupOffers(context.Background(), engine) {
		for _, modality := range offer.Modalities {
			if string(modality) == "image" {
				offers = append(offers, offer)
				break
			}
		}
	}
	return offers
}

// offerPlanFiles is the plan of offer without its identity: its files, each
// staged at the path the engine reads it at and downloaded from its first
// source, and the repository and revision of its first file's source.
func offerPlanFiles(engine AppID, offer registration.ModelOffer, licenseURL string) ModelPlan {
	plan := ModelPlan{Engine: engine, Model: offer.Model, Licenses: []string{offer.License}}
	for i, file := range offer.Files {
		if len(file.Sources) == 0 {
			continue
		}
		locator := file.Sources[0].Locator
		repo, published, _ := strings.Cut(locator, "/resolve/")
		revision, _, _ := strings.Cut(published, "/")
		if i == 0 {
			plan.Repository, plan.Revision = strings.TrimPrefix(repo, "https://huggingface.co/"), revision
		}
		plan.Assets = append(plan.Assets, ModelAsset{ID: file.Role, Role: file.Role, Path: file.Path,
			License: offer.License, LicenseURL: licenseURL,
			Download: PinnedDownload{URL: locator,
				SHA256: strings.TrimPrefix(file.Artifact.Digest, "sha256:"), Bytes: file.Artifact.Size, Label: file.Name}})
		plan.DownloadBytes += file.Artifact.Size
	}
	plan.PeakBytes = plan.DownloadBytes + bf16DiskHeadroom
	return plan
}

func withPlanID(plan ModelPlan) ModelPlan {
	encoded, _ := json.Marshal(plan)
	id := sha256.Sum256(encoded)
	plan.ID = hex.EncodeToString(id[:])
	return plan
}

// recordedOfferPlan is the plan an earlier release recorded for offer, with
// the ID it recorded, or false when no identity was recorded for it.
func recordedOfferPlan(engine AppID, offer registration.ModelOffer) (ModelPlan, bool) {
	identity, ok := offerTexts.Identities[offer.Model]
	if !ok {
		return ModelPlan{}, false
	}
	plan := offerPlanFiles(engine, offer, identity.LicenseURL)
	plan.Name, plan.Source, plan.LicenseText = identity.Name, identity.Source, identity.LicenseText
	plan = withPlanID(plan)
	plan.Title = offer.Title
	return plan, true
}

// offerOnlyPlan is the plan of offer alone. Its ID hashes what an approval
// covers: engine, model, licence and files. The texts a review shows are set
// after the ID, so a reworded title keeps an approval.
func offerOnlyPlan(engine AppID, offer registration.ModelOffer) ModelPlan {
	identity, recorded := offerTexts.Identities[offer.Model]
	licenseURL := offer.LicenseURL
	if licenseURL == "" && recorded {
		licenseURL = identity.LicenseURL
	}
	plan := withPlanID(offerPlanFiles(engine, offer, licenseURL))
	plan.Title, plan.Name, plan.Source = offer.Title, offer.Title, offer.SourcePage
	plan.LicenseText = strings.TrimSpace(offer.License + " " + offer.Terms)
	if recorded {
		plan.Name, plan.Source, plan.LicenseText = identity.Name, identity.Source, identity.LicenseText
	}
	return plan
}

// resolveOfferPlan is the plan in use for offer: the plan an earlier release
// recorded when a model journal beside journal holds it approved, else the
// plan of the offer alone. An equal ID proves the same files, since the ID
// hashes each file's path, SHA-256 and size. When a model journal that may
// record it cannot be read at that moment, the recorded plan is unavailable:
// the recorded plan stays in use with a log line, and no new plan replaces it.
func resolveOfferPlan(journal Journal, engine AppID, offer registration.ModelOffer) ModelPlan {
	recorded, ok := recordedOfferPlan(engine, offer)
	if !ok || journal.Path == "" {
		return offerOnlyPlan(engine, offer)
	}
	name, err := findModelJournal(filepath.Dir(journal.Path), recorded.ID)
	if err == nil && name != "" {
		var approved bool
		approved, err = journalFileApproved(name)
		if approved {
			return recorded
		}
	}
	if err != nil {
		slog.Warn("the recorded plan of {model} is unavailable and stays in use: {cause}", "component", "setup", "model", offer.Model, "cause", err)
		return recorded
	}
	return offerOnlyPlan(engine, offer)
}

// journalFileApproved reports whether the model journal at path records its
// plan as approved, or errModelJournalsUnavailable when it cannot be read.
func journalFileApproved(path string) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		slog.Warn("the model journal {path} could not be read for its approval: {cause}", "component", "setup", "path", filepath.Base(path), "cause", err)
		return false, errModelJournalsUnavailable
	}
	return journalApproved(raw), nil
}

// PictureOfferPlan is the plan in use for the offer of model by engine's
// package, resolved against the model journals beside journal.
func PictureOfferPlan(journal Journal, engine AppID, model string) (ModelPlan, bool) {
	offer, ok := catalogOffer(string(engine), model)
	if !ok {
		return ModelPlan{}, false
	}
	return resolveOfferPlan(journal, engine, offer), true
}

// recommendedOfferPlan gives the plan of engine's recommended picture offer,
// the first image offer its package lists.
func recommendedOfferPlan(engine AppID) func(Journal) ModelPlan {
	return func(journal Journal) ModelPlan {
		offers := catalogImageOffers(string(engine))
		if len(offers) == 0 {
			return ModelPlan{}
		}
		return resolveOfferPlan(journal, engine, offers[0])
	}
}

// otherOfferPlans are engine's picture offers after the recommended one, each
// with the journal name an earlier release gave it, if any.
func otherOfferPlans(engine AppID, journals map[string]string) []pictureOfferRecipe {
	var recipes []pictureOfferRecipe
	offers := catalogImageOffers(string(engine))
	for i := 1; i < len(offers); i++ {
		offer := offers[i]
		recipes = append(recipes, pictureOfferRecipe{journal: journals[offer.Model],
			plan: func(journal Journal) ModelPlan { return resolveOfferPlan(journal, engine, offer) }})
	}
	return recipes
}
