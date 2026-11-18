package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	jobapi "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// EnginePackage is an engine package as the catalogue lists it: the title a
// person reads and its archive's pinned download.
type EnginePackage struct {
	Title    string
	Download PinnedDownload
}

// Modalities a package can be the catalogue's default engine for.
const (
	ModalityChat  = "chat"
	modalityVideo = "video"
)

// CatalogPackage is one entry of the signed engine catalogue: the package
// name, which names its root under <core tools>/engines, its title and
// archive download, the modalities it is the default for, and for a default
// package the offers of its models.json with the identities earlier
// releases recorded for them.
type CatalogPackage struct {
	Name       string
	Version    string
	Title      string
	Download   PinnedDownload
	DefaultFor []string
	Offers     []registration.ModelOffer
	Identities map[string]offerIdentity
}

// offerIdentity is the review text and licence an earlier release recorded
// for an offer, as that release's plan ID hashes them.
type offerIdentity struct {
	Names       []string `json:"names"`
	Repository  string   `json:"repository"`
	Revision    string   `json:"revision"`
	Source      string   `json:"source"`
	LicenseText string   `json:"license_text"`
	Licenses    []string `json:"licenses"`
	LicenseURL  string   `json:"license_url"`
}

type catalogDocument struct {
	Packages []struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Title   string `json:"title"`
		Archive struct {
			Name   string `json:"name"`
			URL    string `json:"url"`
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		} `json:"archive"`
		DefaultFor []string                 `json:"default_for"`
		Offers     json.RawMessage          `json:"offers"`
		Identities map[string]offerIdentity `json:"recorded_identities"`
	} `json:"packages"`
}

// engineCatalogJSON is the signed engine catalogue Setup reads. A test
// replaces it.
var engineCatalogJSON = func() []byte { return modelhost.EngineCatalogJSON }

// catalogPackages reads every entry of the engine catalogue. An entry whose
// offers cannot be read keeps its other facts and offers nothing, with one
// log line; a package without a title shows its name, with one log line.
func catalogPackages() []CatalogPackage {
	var catalog catalogDocument
	if err := json.Unmarshal(engineCatalogJSON(), &catalog); err != nil {
		slog.Warn("the engine catalogue: {cause}", "component", "setup", "cause", err)
		return nil
	}
	var out []CatalogPackage
	for _, p := range catalog.Packages {
		title := p.Title
		if title == "" {
			slog.Info("the engine package {app} has no title; showing its name", "component", "setup", "app", p.Name)
			title = p.Name
		}
		pkg := CatalogPackage{Name: p.Name, Version: p.Version, Title: title, DefaultFor: p.DefaultFor, Identities: p.Identities,
			Download: PinnedDownload{URL: p.Archive.URL, SHA256: p.Archive.SHA256, Bytes: p.Archive.Size, Label: p.Archive.Name}}
		if len(p.Offers) > 0 {
			raw := []byte(`{"offers":` + string(p.Offers) + `}`)
			if offers, err := registration.DecodeModelOffers(raw); err != nil {
				slog.Warn("the engine catalogue's offers of {app} cannot be read: {cause}", "component", "setup", "app", p.Name, "cause", err)
			} else {
				pkg.Offers = offers.Offers
			}
		}
		out = append(out, pkg)
	}
	return out
}

// DefaultEnginePackage is the catalogue's default package for modality:
// the entry whose default_for names it. With none, or with two, the answer
// is false, with one log line.
func DefaultEnginePackage(modality string) (CatalogPackage, bool) {
	var found []CatalogPackage
	for _, p := range catalogPackages() {
		if slices.Contains(p.DefaultFor, modality) {
			found = append(found, p)
		}
	}
	if len(found) != 1 {
		slog.Info("the engine catalogue names {found} default packages for {modality}", "component", "setup", "found", len(found), "modality", modality)
		return CatalogPackage{}, false
	}
	return withInstalledOffers(found[0], modality), true
}

// installedPackageRoots are the package roots installed with standing.
// Tests replace it.
var installedPackageRoots = product.InstalledPackageRoots

// withInstalledOffers is p with the offers and recorded identities of its
// installed package root, when one of the same package name offers
// modality. The catalogue's copy stands while no installed package does.
func withInstalledOffers(p CatalogPackage, modality string) CatalogPackage {
	for _, root := range installedPackageRoots() {
		if root.Name != p.Name {
			continue
		}
		installed := p
		installed.Offers, installed.Identities = root.Models.Offers, nil
		if root.Version != "" {
			installed.Version = root.Version
		}
		for model, raw := range root.Models.Identities {
			var identity offerIdentity
			if err := json.Unmarshal(raw, &identity); err != nil {
				slog.Warn("the installed {app} package's identity of {model} cannot be read: {cause}", "component", "setup", "app", p.Name, "model", model, "cause", err)
				continue
			}
			if installed.Identities == nil {
				installed.Identities = map[string]offerIdentity{}
			}
			installed.Identities[model] = identity
		}
		if len(installed.OffersOf(modality)) != 0 {
			return installed
		}
		slog.Info("the installed {app} package offers no {modality} model; the catalogue's copy stands", "component", "setup", "app", p.Name, "modality", modality)
	}
	return p
}

// OffersOf are the package's offers of modality, in its models.json order;
// the first is the recommended one.
func (p CatalogPackage) OffersOf(modality string) []registration.ModelOffer {
	var out []registration.ModelOffer
	for _, offer := range p.Offers {
		for _, m := range offer.Modalities {
			if string(m) == modality {
				out = append(out, offer)
				break
			}
		}
	}
	return out
}

// codingModel is offer as a single-file chat model with the identity
// recorded for it.
func (p CatalogPackage) codingModel(offer registration.ModelOffer) (codingModel, bool) {
	identity, ok := p.Identities[offer.Model]
	if !ok || len(offer.Files) != 1 || len(identity.Licenses) == 0 {
		return codingModel{}, false
	}
	file, ok := huggingFaceFile(offer.Files[0])
	if !ok || file.repository != identity.Repository || file.revision != identity.Revision {
		return codingModel{}, false
	}
	return codingModel{model: offer.Model, title: offer.Title, repo: identity.Repository, revision: identity.Revision,
		file: file.path, sha256: file.sha256, size: file.bytes, licenseText: identity.LicenseText,
		licenseURL: identity.LicenseURL, source: identity.Source, licenses: identity.Licenses}, true
}

// CatalogEnginePackage is the catalogue's package pkg with the archive
// name. A package without a title shows pkg, with one log line.
func CatalogEnginePackage(pkg, archive string) (EnginePackage, bool) {
	for _, p := range catalogPackages() {
		if p.Name == pkg && p.Download.Label == archive && p.Download.URL != "" {
			return EnginePackage{Title: p.Title, Download: p.Download}, true
		}
	}
	return EnginePackage{}, false
}

// ErrEnginePackageMissing is an engine package whose local copy is absent
// or differs from its pin and whose download did not arrive.
var ErrEnginePackageMissing = errors.New("the engine package is missing")

// FetchEnginePackage has the download service fetch pin and links the
// result to dest, replacing a file there. A download the release has not
// published, or one the service cannot reach, is ErrEnginePackageMissing.
func FetchEnginePackage(ctx context.Context, transfer Transfer, pin PinnedDownload, dest string) error {
	work, err := downloadPinnedIntegration(ctx, pin, transfer, workKey("engine-"+pin.Label, Artifact{SHA256: pin.SHA256}))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrEnginePackageMissing, err)
	}
	linker, ok := transfer.(ResultLinker)
	if !ok {
		return errors.New("OpenAbstractions Downloads cannot link the engine archive")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	if err := os.Remove(dest); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	outcome, err := linker.Link(ctx, work, dest)
	if err != nil {
		return err
	}
	if outcome != jobapi.LinkOutcomeLinked {
		return fmt.Errorf("placing %s: OpenAbstractions Downloads answered %v", pin.Label, outcome)
	}
	return nil
}

// EngineMissing is an engine package that neither its local copy nor its
// download could supply. Sentence is what the person reads; Pictures says
// the picture engine is missing, else chat's. The step's Try again runs the
// staging again.
type EngineMissing struct {
	Sentence string
	Pictures bool
	Cause    error
}

func (e *EngineMissing) Error() string { return e.Sentence + ": " + e.Cause.Error() }
func (e *EngineMissing) Unwrap() error { return e.Cause }

// EngineNotDownloaded is the sentence for a package whose download failed,
// with what needs it ("Chat"), its title and size as the catalogue gives
// them.
func EngineNotDownloaded(need, title, size string) string {
	return fmt.Sprintf("%s needs %s (%s), and it could not be downloaded.", need, title, size)
}

// AppsBytes is n bytes as Apps shows a size: whole MB below 1000 MB, else
// GB with one decimal.
func AppsBytes(n int64) string {
	mb := (n + 1<<19) >> 20
	if mb < 1 {
		mb = 1
	}
	if mb < 1000 {
		return fmt.Sprintf("%d MB", mb)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/(1<<30)), ".0") + " GB"
}

// Who needs an engine package, as EngineNotDownloaded starts its sentence.
const (
	NeedChat     = "Chat"
	needPictures = "Making pictures"
)

// engineArchive is one engine package's archive and the two places it comes
// from: the local copy its "OpenAbstractions for <product>" package places
// beside the core's programs, and the catalogue's download, kept in
// Downloaded. Chat and pictures stage their engines through it.
type engineArchive struct {
	// Package is the reviewed package name and Archive its archive's file
	// name, as the engine catalogue lists them.
	Package, Archive string
	// Size is the archive's pinned size, shown when the catalogue lists no
	// download.
	Size int64
	// Need starts the sentence a person reads: NeedChat or needPictures.
	Need string
	// Local is the package's copy and Downloaded where a download is kept.
	Local, Downloaded string
	// Verify proves a file against the archive's pin.
	Verify   func(ctx context.Context, path string) error
	Transfer Transfer
}

// Resolve is the archive to stage from: the local copy when it proves, else
// a download kept from before, else a new download through Transfer, proved
// the same way. A local copy with other bytes is skipped with a log line.
// When neither supplies it, the error is an EngineMissing whose sentence
// names the package and its size.
func (e engineArchive) Resolve(ctx context.Context) (string, error) {
	err := e.Verify(ctx, e.Local)
	if err == nil {
		return e.Local, nil
	}
	slog.Warn("the local engine copy {local} is not used: {cause}", "component", "setup", "local", e.Local, "cause", err)
	pictures := e.Need == needPictures
	pkg, ok := CatalogEnginePackage(e.Package, e.Archive)
	if !ok {
		slog.Info("the engine catalogue lists no download of {package} {archive}", "component", "setup", "package", e.Package, "archive", e.Archive)
		return "", &EngineMissing{Sentence: EngineNotDownloaded(e.Need, e.Package, AppsBytes(e.Size)), Pictures: pictures, Cause: err}
	}
	if e.Verify(ctx, e.Downloaded) == nil {
		return e.Downloaded, nil
	}
	if err = FetchEnginePackage(ctx, e.Transfer, pkg.Download, e.Downloaded); err == nil {
		err = e.Verify(ctx, e.Downloaded)
	}
	if err != nil {
		slog.Warn("downloading {archive} from {u_r_l}: {cause}", "component", "setup", "archive", e.Archive, "u_r_l", pkg.Download.URL, "cause", err)
		return "", &EngineMissing{Sentence: EngineNotDownloaded(e.Need, pkg.Title, AppsBytes(pkg.Download.Bytes)), Pictures: pictures, Cause: err}
	}
	return e.Downloaded, nil
}
