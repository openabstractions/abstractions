package gateway

import (
	"context"
	"fmt"
	"slices"
	"strings"

	facade "github.com/openabstractions/abstraction-facade/go/client"
	model "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
)

// setupOffer is one reviewed model OpenAbstractions Setup sets up for a use:
// the name a call asks for, its title, the profile it serves, the setup use
// (oa_setup_prepare's word), its download, the memory free for models it
// needs and its measured preset times.
type setupOffer struct {
	name, title, profile, use string
	download, need            int64
	presets                   []PresetTime
}

// PresetTime is one measured run of a model's preset on its reviewed engine:
// the size, the frames for a video, and the seconds it took.
type PresetTime struct {
	Size    string `json:"size"`
	Frames  int    `json:"frames,omitempty"`
	Seconds int64  `json:"seconds"`
}

// setupOffers are the reviewed sets Setup sets up beside the catalogue's
// chat models: the host's video offer (EngineFacts.VideoSetupModel) and its
// picture offer (EngineFacts.PictureSetupModel), whose download and lease
// come from the host's catalog offer.
func setupOffers(ctx context.Context) []setupOffer {
	var offers []setupOffer
	if name, title, ok := engineFacts().VideoSetupModel(); ok {
		download, need, presets := engineFacts().VideoSetupNeeds()
		offers = append(offers, setupOffer{name: name, title: title, profile: "video", use: "video", download: download, need: need, presets: presets})
	}
	name, title, _, ok := engineFacts().PictureSetupModel(ctx)
	if !ok {
		return offers
	}
	download, need := engineFacts().PictureSetupNeeds(ctx)
	return append(offers, setupOffer{name: name, title: title, profile: "image", use: "image", download: download, need: need})
}

// setupOfferNamed is the offer a model name asks for, by name or title.
func setupOfferNamed(ctx context.Context, name string) (setupOffer, bool) {
	for _, offer := range setupOffers(ctx) {
		if strings.EqualFold(offer.name, name) || strings.EqualFold(offer.title, name) {
			return offer, true
		}
	}
	return setupOffer{}, false
}

// aboutGB is a download size as a person reads it: about 41 GB.
func aboutGB(bytes int64) string {
	gb := float64(bytes) / 1e9
	if gb < 1 {
		return fmt.Sprintf("about %.1f GB", gb)
	}
	return fmt.Sprintf("about %.0f GB", gb)
}

// setupNeeded lists what Setup can set up on this computer and nothing here
// serves or holds yet: the catalogue's chat models that fit, and the
// reviewed video and picture sets whose need fits the memory free for
// models. A catalogue that cannot be read lists the sets unfiltered.
func (o *OA) setupNeeded(ctx context.Context, listed []Model) []Model {
	known := func(names ...string) bool {
		for _, m := range listed {
			for _, name := range names {
				if strings.EqualFold(m.Family, name) || strings.EqualFold(m.Name, name) || slices.ContainsFunc(m.Aliases, func(a string) bool { return strings.EqualFold(a, name) }) {
					return true
				}
			}
		}
		return false
	}
	pool := int64(-1)
	var out []Model
	if catalog, err := o.machine.ResolveModelCatalog(ctx, facade.Requirements{Scope: facade.ScopeLocal}); err == nil {
		if fit, err := catalog.WithContext(ctx).Fit(model.CatalogUseCode); err == nil && fit.Outcome == model.FitOutcomeFitted {
			pool = fit.PoolBytes
			for _, e := range fit.Entries {
				if e.Availability != model.AvailabilityDownload || e.Machine != "" || e.Fit == model.FitNo || known(e.Family, e.Title) {
					continue
				}
				out = append(out, Model{Family: e.Family, Name: e.Title, Aliases: []string{}, Profiles: []string{"chat"},
					SetupNeeded: true, SetupUse: "code", DownloadBytes: e.DownloadBytes})
			}
		}
	}
	for _, offer := range setupOffers(ctx) {
		if known(offer.name, offer.title) || pool >= 0 && pool < offer.need {
			continue
		}
		out = append(out, Model{Family: offer.name, Name: offer.title, Aliases: []string{}, Profiles: []string{offer.profile},
			SetupNeeded: true, SetupUse: offer.use, DownloadBytes: offer.download, PresetTimes: offer.presets})
	}
	return out
}
