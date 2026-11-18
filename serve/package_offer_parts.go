package main

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// offerPartFault is one plain sentence for the first file of offers whose
// role names no part of manifest, or "" when every file names one. A
// manifest that declares no parts takes its files its own way.
func offerPartFault(manifest *engine.EngineManifest, offers []registration.ModelOffer) string {
	if len(manifest.Parts) == 0 {
		return ""
	}
	var parts []string
	for _, p := range manifest.Parts {
		parts = append(parts, p.Role)
	}
	for _, offer := range offers {
		for _, file := range offer.Files {
			if !slices.Contains(parts, file.Role) {
				return fmt.Sprintf("%s offers %s with the part %q, which %s does not declare; name each file by one of its parts: %s.",
					packageOffersFile, offer.Model, file.Role, enginePackageManifest, strings.Join(parts, ", "))
			}
		}
	}
	return ""
}

// rootOfferPartFault reads dir's models.json, when it has one, and checks
// its offers against manifest.
func rootOfferPartFault(dir string, manifest *engine.EngineManifest) string {
	raw, err := readInstalledOffersFile(filepath.Join(dir, packageOffersFile))
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		return fmt.Sprintf("%s cannot be read: %v.", packageOffersFile, err)
	}
	offers, err := decodePackageOffers(raw)
	if err != nil {
		return fmt.Sprintf("%s is not a list of model offers: %v.", packageOffersFile, err)
	}
	return offerPartFault(manifest, offers)
}
