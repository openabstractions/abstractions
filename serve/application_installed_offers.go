package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// installedPackageOffers is one installed engine package's models.json after
// its installed-file proof (rulings AK and AI). sha is the hex SHA-256 of the
// bytes read. Its offers make no kept, Ready or Router claim.
type installedPackageOffers struct {
	file   product.EngineOffersFile
	sha    string
	offers []registration.ModelOffer
}

// installedEngineOffers is the platform's installed-file proof. Tests
// replace it.
var installedEngineOffers = product.InstalledEngineOffers

// readInstalledPackageOffers reads every proven models.json. A file that is
// missing, unreadable or fails its decoder shows no rows and writes a log
// line.
func readInstalledPackageOffers(ctx context.Context) []installedPackageOffers {
	files, err := installedEngineOffers(ctx)
	if err != nil {
		log.Printf("applications: the installed engine packages' offers could not be read: %v", err)
	}
	var out []installedPackageOffers
	for _, file := range files {
		raw, err := readInstalledOffersFile(file.Path)
		if err != nil {
			log.Printf("applications: the offers of the installed %s package show no rows: %v", file.Engine, err)
			continue
		}
		list, err := product.DecodePackageModels(raw)
		if err != nil {
			log.Printf("applications: the offers of the installed %s package are unreadable and show no rows: %v", file.Engine, err)
			continue
		}
		out = append(out, installedPackageOffers{file: file, sha: applicationV3Hash(raw), offers: list.Offers})
	}
	return out
}

// readInstalledOffersFile reads the regular file the installer record names,
// bounded like the Registry's stored offers.
func readInstalledOffersFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, providerOffersFileLimit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > providerOffersFileLimit {
		return nil, errors.New("models.json exceeds its bound")
	}
	return raw, nil
}

// installedOfferSubmissions repeats the installed-file proof, or reads the
// package roots' offers anew, and returns the
// planned offer's files when the same product still records the same bytes
// at the same path and the offer encodes byte for byte as planned. Nil means
// the offer changed.
func installedOfferSubmissions(ctx context.Context, plan modelOfferPlan, roots []installedPackageOffers, credentialFor func(locator string) string) ([]job.Submission, error) {
	for _, pkg := range append(readInstalledPackageOffers(ctx), roots...) {
		if pkg.file.Product != plan.product || pkg.file.Path != plan.path || pkg.sha != plan.revision {
			continue
		}
		if plan.position < 0 || plan.position >= len(pkg.offers) {
			return nil, nil
		}
		return plannedOfferSubmissions(plan, &pkg.offers[plan.position], credentialFor)
	}
	return nil, nil
}
