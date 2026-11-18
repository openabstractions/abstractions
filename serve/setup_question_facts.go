package main

import (
	"context"
	"errors"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

type setupFactsCheck func(context.Context, string, asks.SetupModelFact) error

func (q *setupRequests) validateFacts(ctx context.Context, d *applicationDirectory, v asks.SetupQuestionFacts) error {
	if _, err := asks.SetupFactSlots(v); err != nil {
		return err
	}
	if !d.lock(ctx) {
		return ctx.Err()
	}
	err := d.withRegistrationReadLocked(ctx, func(descriptors map[string]wire.ApplicationDescriptor) error {
		seen := map[string]bool{}
		for _, target := range v.Targets {
			current, ok := descriptors[target.Name]
			revision := "" // Published legacy directory records have no revision.
			if d.v3 != nil {
				if entry, exists := d.v3.entries[target.Name]; exists && entry.servesApplication(target.Name) {
					ok = true
					current.Program = d.v3.files[target.Name].Source.Program
					revision = entry.Revision
				}
			}
			if seen[target.Name] || !identity.ValidSubjectProgram(target.Program) || ok && (!identity.SameSubjectProgram(current.Program, target.Program) || target.Revision != revision) || !ok && target.Revision != "" {
				return errors.New("setup: target changed")
			}
			seen[target.Name] = true
		}
		return nil
	})
	d.unlock()
	if err != nil {
		return err
	}
	check := q.factsCheck.Load()
	if check == nil {
		return errors.New("setup: model references unavailable")
	}
	if v.Code != nil {
		if err := (*check)(ctx, "code", v.Code.Ref); err != nil {
			return err
		}
	}
	if v.Picture != nil {
		if err := (*check)(ctx, "image", v.Picture.Ref); err != nil {
			return err
		}
	}
	if v.Video != nil {
		if err := setupVideoFactCheck(*v.Video); err != nil {
			return err
		}
	}
	return nil
}

// setupVideoFactCheck admits a video fact that names a video offer of an
// installed engine package by its own name, title, licence and memory need.
// The fact is display data: it grants nothing, and the answered work gets
// the offer's pinned files itself.
func setupVideoFactCheck(v asks.SetupVideoFact) error {
	offer, _, ok := installedVideoOffer(v.Model)
	if !ok {
		return errors.New("setup: no installed engine package offers the video model")
	}
	title, _ := product.VideoOfferWords(offer)
	license, _ := product.OfferLicence(offer)
	served := v.DownloadBytes == 0 && v.PeakBytes == 0
	if v.Title != title || v.License != license || v.MemoryBytes != product.OfferNeed(offer) || !served && v.DownloadBytes < product.OfferSize(offer) {
		return errors.New("setup: video model set changed")
	}
	return nil
}
