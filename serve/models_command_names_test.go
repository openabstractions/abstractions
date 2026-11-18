package main

import (
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The models command's help names no model a package offers.
func TestModelsUsageNamesNoOfferedModel(t *testing.T) {
	for _, use := range []string{"chat", "image", "video"} {
		for _, offer := range product.DefaultPackageOffers(use) {
			if strings.Contains(modelsUsage, offer.Model) {
				t.Errorf("the models help names %s's model %q", use, offer.Model)
			}
		}
	}
}
