package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	jobapi "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// EnginePackage is an engine package as the catalogue lists it: the title a
// person reads and its archive's pinned download.
type EnginePackage struct {
	Title    string
	Download PinnedDownload
}

// CatalogEnginePackage is the catalogue's package pkg with the archive
// name. A package without a title shows pkg, with one log line.
func CatalogEnginePackage(pkg, archive string) (EnginePackage, bool) {
	var catalog struct {
		Packages []struct {
			Name    string `json:"name"`
			Title   string `json:"title"`
			Archive struct {
				Name   string `json:"name"`
				URL    string `json:"url"`
				Size   int64  `json:"size"`
				SHA256 string `json:"sha256"`
			} `json:"archive"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(modelhost.EngineCatalogJSON, &catalog); err != nil {
		log.Printf("setup: the engine catalogue: %v", err)
		return EnginePackage{}, false
	}
	for _, p := range catalog.Packages {
		if p.Name == pkg && p.Archive.Name == archive && p.Archive.URL != "" {
			title := p.Title
			if title == "" {
				log.Printf("setup: the engine package %s has no title; showing its name", pkg)
				title = pkg
			}
			return EnginePackage{Title: title, Download: PinnedDownload{URL: p.Archive.URL, SHA256: p.Archive.SHA256, Bytes: p.Archive.Size, Label: archive}}, true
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

// EngineMissing is chat's engine package that neither its local copy nor
// its download could supply. Sentence is what the person reads; the step's
// Try again runs the staging again.
type EngineMissing struct {
	Sentence string
	Cause    error
}

func (e *EngineMissing) Error() string { return e.Sentence + ": " + e.Cause.Error() }
func (e *EngineMissing) Unwrap() error { return e.Cause }

// EngineNotDownloaded is the sentence for a package whose download failed,
// with its title and size as the catalogue gives them.
func EngineNotDownloaded(title, size string) string {
	return fmt.Sprintf("Chat needs %s (%s), and it could not be downloaded.", title, size)
}
