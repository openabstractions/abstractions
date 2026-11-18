package product

import (
	"context"
	"log"
	"os"
)

// OfferedDigests maps every file digest an offer names to the file's name: the offers of each
// installed engine package, read from the models.json its installer
// records or from its package root, and the offers the engine catalogue
// compiled into the core records for every engine, installed or not. An
// unreadable file writes a log line and names nothing.
func OfferedDigests(ctx context.Context) map[string]string {
	out := map[string]string{}
	add := func(offers []PackageModels) {
		for _, models := range offers {
			for _, offer := range models.Offers {
				for _, file := range offer.Files {
					if file.Artifact.Digest != "" {
						out[file.Artifact.Digest] = file.Name
					}
				}
			}
		}
	}
	files, err := installedOffersFiles(ctx)
	if err != nil {
		log.Printf("engine offers: the installed packages' offers could not all be read: %v", err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file.Path)
		if err == nil {
			var models PackageModels
			if models, err = DecodePackageModels(raw); err == nil {
				add([]PackageModels{models})
				continue
			}
		}
		log.Printf("engine offers: the installed %s package's offers are unreadable: %v", file.Engine, err)
	}
	for _, root := range installedRoots() {
		add([]PackageModels{root.Models})
	}
	for digest, name := range RecordedOfferDigests() {
		out[digest] = name
	}
	return out
}

// RecordedOfferDigests maps every file digest the offers of the engine
// catalogue compiled into the core name, for every engine, to the file's
// name.
func RecordedOfferDigests() map[string]string {
	out := map[string]string{}
	for _, entry := range engineOffersCatalog {
		for _, offer := range entry.Offers {
			for _, file := range offer.Files {
				if file.Artifact.Digest != "" {
					out[file.Artifact.Digest] = file.Name
				}
			}
		}
	}
	return out
}
