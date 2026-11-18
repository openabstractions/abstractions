package main

import (
	"context"
	"log"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	"github.com/openabstractions/abstraction-download/go/archive"
	modelservice "github.com/openabstractions/abstraction-model/go/service"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// chosenOfferKeeps keeps confirmed model members under DL-R61. Job's durable
// offer member identifies a person's chosen download. The runtime's compiled
// pins identify automatic keeps. Download supplies the proven path and bounds.
type chosenOfferKeeps struct {
	pins     map[string]bool
	accepted func(context.Context, string) ([]byte, bool, error)
	logf     func(format string, args ...any)
}

func compiledArchiveModelPins() map[string]bool {
	pins := make(map[string]bool)
	for _, pin := range modelservice.CatalogModelDigests() {
		pins[pin] = true
	}
	for _, set := range modelhost.ModelSets {
		for _, file := range set.Files {
			pins["sha256:"+file.SHA256] = true
			if source, ok := modelhost.Derived(file); ok {
				pins["sha256:"+source.SHA256] = true
			}
		}
	}
	for id := range product.EngineInstallers() {
		for _, set := range product.CatalogEngineSets(id) {
			for _, file := range set.Files {
				pins[file.Artifact.Digest] = true
			}
		}
	}
	return pins
}

func (k *chosenOfferKeeps) modelMember(ctx context.Context, operation string, artifact download.Artifact) (download.ModelArchiveMember, error) {
	accepted, err := k.acceptedMember(ctx, operation, artifact)
	if err != nil {
		return download.ModelArchiveUnconfirmed, err
	}
	if accepted {
		return download.ModelArchiveAcceptedOffer, nil
	}
	if k.pins[artifact.Digest] {
		return download.ModelArchivePinned, nil
	}
	return download.ModelArchiveUnconfirmed, nil
}

func (k *chosenOfferKeeps) acceptedMember(ctx context.Context, operation string, artifact download.Artifact) (bool, error) {
	if k.accepted == nil {
		return false, nil
	}
	raw, accepted, err := k.accepted(ctx, operation)
	if err != nil {
		k.logLine("offer download: accepted work %s could not be read: %v", operation, err)
		return false, err
	}
	if !accepted {
		return false, nil
	}
	plan, err := request.Decode(raw)
	if err != nil || plan.Artifact.Digest != artifact.Digest || plan.Artifact.Size != artifact.Size {
		k.logLine("offer download: artifact did not match the accepted work %s", operation)
		return false, nil
	}
	return true, nil
}

// proven wakes the existing chosen writer. The download's staged bytes
// and queue record are already durable when Proven hears the result.
func (k *chosenOfferKeeps) proven(d download.ProvenDelivery) {
	if d.ModelMember != download.ModelArchiveUnconfirmed {
		archive.ResumeWrites()
	}
}

func (k *chosenOfferKeeps) logLine(format string, args ...any) {
	if k.logf != nil {
		k.logf(format, args...)
		return
	}
	log.Printf(format, args...)
}
