package product

import (
	"log"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	modelservice "github.com/openabstractions/abstraction-model/go/service"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// DefaultPackageOffers are the offers of the package whose default_for
// names modality: its installed root's, else the engine catalogue's copy
// while it is not installed.
func DefaultPackageOffers(modality string) []registration.ModelOffer {
	name, _, offers, ok := modelhost.DefaultPackage(modality)
	if !ok {
		return nil
	}
	for _, root := range installedRoots() {
		if root.Name == name {
			return root.Models.Offers
		}
	}
	return offers
}

// FirstOfferOf is the first offer of modality among the default package's
// offers, its recommended one.
func FirstOfferOf(modality string) (registration.ModelOffer, bool) {
	for _, offer := range DefaultPackageOffers(modality) {
		if slices.Contains(offer.Modalities, modality) {
			return offer, true
		}
	}
	return registration.ModelOffer{}, false
}

// FirstInstalledOffer is the first offer of modality among the installed
// engine packages' offers.
func FirstInstalledOffer(modality string) (registration.ModelOffer, bool) {
	for _, root := range installedRoots() {
		for _, offer := range root.Models.Offers {
			if slices.Contains(offer.Modalities, modality) {
				return offer, true
			}
		}
	}
	return registration.ModelOffer{}, false
}

// videoSetupModel is the video offer Setup offers: the first video offer of
// the installed engine packages. The title drops the offer's parenthesised
// note.
func videoSetupModel() (name, title string, ok bool) {
	offer, ok := FirstInstalledOffer("video")
	if !ok {
		log.Printf("video setup: no installed engine package offers a video model")
		return "", "", false
	}
	title, _ = VideoOfferWords(offer)
	return offer.Model, title, true
}

// videoSetupNeeds is that offer's download, the sum of its files, its peak
// memory and its measured times.
func videoSetupNeeds() (download, need int64, presets []gateway.PresetTime) {
	offer, ok := FirstInstalledOffer("video")
	if !ok {
		return 0, 0, nil
	}
	download, need = OfferSize(offer), OfferNeed(offer)
	for _, run := range offer.Timings {
		presets = append(presets, gateway.PresetTime{Size: run.Size, Frames: int(run.Frames), Seconds: run.Seconds})
	}
	return download, need, presets
}

// InstalledVideoOffer is the video offer whose model is name among the
// offers of the installed engine packages, and that package's name. A
// package that is not installed offers nothing here.
func InstalledVideoOffer(name string) (registration.ModelOffer, string, bool) {
	for _, root := range installedRoots() {
		for _, offer := range root.Models.Offers {
			if offer.Model == name && slices.Contains(offer.Modalities, "video") {
				return offer, root.Name, true
			}
		}
	}
	return registration.ModelOffer{}, "", false
}

// VideoOfferWords are a video offer's name as Setup says it, its title
// before the parenthesised note, and what it makes: the note,
// "LTX-2.5 (video with sound)" makes "video with sound", or its modalities
// joined in words where the title has no note.
func VideoOfferWords(offer registration.ModelOffer) (title, makes string) {
	title, note, _ := strings.Cut(offer.Title, " (")
	if title == "" {
		title = offer.Model
	}
	if makes = strings.TrimSuffix(note, ")"); makes == "" {
		makes = strings.Join(offer.Modalities, " and ")
	}
	return title, makes
}

// OfferLicence is the licence Setup names for an offer: its terms, else
// its licence, and the terms' link.
func OfferLicence(offer registration.ModelOffer) (name, url string) {
	if offer.Terms != "" {
		return offer.Terms, offer.LicenseURL
	}
	return offer.License, offer.LicenseURL
}

// OfferNeed is the memory a launch of an offer needs at its own settings,
// by the model library's LaunchNeed.
func OfferNeed(offer registration.ModelOffer) int64 {
	return modelservice.LaunchNeed(offerLaunchFacts(offer), 0)
}

// offerLaunchFacts are an offer's memory facts with its files' total size.
func offerLaunchFacts(offer registration.ModelOffer) modelservice.LaunchFacts {
	facts := modelservice.LaunchFacts{Files: OfferSize(offer)}
	if offer.MaxContext != nil {
		facts.MaxContext = *offer.MaxContext
	}
	if r := offer.Resources; r != nil {
		if r.Base != nil {
			facts.Base = *r.Base
		}
		if r.Peak != nil {
			facts.Peak, facts.HasPeak = *r.Peak, true
		}
		if r.KvBytesPerToken != nil {
			facts.KVBytesPerToken = *r.KvBytesPerToken
		}
		if r.ConversationSlots != nil {
			facts.Slots = int64(*r.ConversationSlots)
		}
	}
	return facts
}

// OfferSize is the sum of an offer's file sizes.
func OfferSize(offer registration.ModelOffer) int64 {
	var size int64
	for _, f := range offer.Files {
		size += f.Artifact.Size
	}
	return size
}
