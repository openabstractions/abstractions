package main

import (
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// A video set an earlier version's line serves keeps that one entry: the
// package's offer of the same set adds no second one on its own facet,
// while a set no other facet serves, and the facet's own, are added.
func TestOfferOfASetServedElsewhereAddsNoEntry(t *testing.T) {
	servedBy := map[string]string{"video\x00ltx-2.5": "old\x00modelhost", "video\x00own": "pkg\x00modelhost-video"}
	offer := func(model string) registration.ModelOffer {
		return registration.ModelOffer{Model: model, Modalities: []string{"video"}}
	}
	if !servedElsewhere(servedBy, offer("ltx-2.5"), "pkg\x00modelhost-video") {
		t.Fatal("a set the earlier line serves gets a second entry")
	}
	if servedElsewhere(servedBy, offer("fastwan2.2-ti2v-5b"), "pkg\x00modelhost-video") || servedElsewhere(servedBy, offer("own"), "pkg\x00modelhost-video") {
		t.Fatal("a set served nowhere else is left out")
	}
}
