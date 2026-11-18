package main

import (
	"context"
	"log"
	"path/filepath"

	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// modelHostEngineTransfer is the download service the chat engine's
// download goes through. A test replaces it.
var modelHostEngineTransfer = func() setup.Transfer { return setup.PublicTransfer{} }

// modelHostEngineArchive is the archive the chat engine stages from: the
// local copy "OpenAbstractions for llama.cpp" places beside the core's
// programs when it matches the pin, else the catalogue's download of the same
// archive, fetched by the download service into the model host's state and
// checked against the same pin. A local copy with other bytes is skipped
// with a log line. When neither supplies it, the error is a
// setup.EngineMissing whose sentence names the package and its size.
func (p *servicePanel) modelHostEngineArchive(ctx context.Context, home setup.Home, programs modelHostPrograms, pin modelHostPin) (string, error) {
	local := modelHostBundledArchivePath(programs, pin)
	err := verifyModelHostPinnedArchive(ctx, local, pin.Bundle)
	if err == nil {
		return local, nil
	}
	log.Printf("model hosting: the local engine copy %s is not used: %v", local, err)
	pkg, ok := setup.CatalogEnginePackage(modelhost.ChatPackage, pin.Bundle.Name)
	if !ok {
		log.Printf("model hosting: the engine catalogue lists no download of %s %s", modelhost.ChatPackage, pin.Bundle.Name)
		return "", &setup.EngineMissing{Sentence: setup.EngineNotDownloaded(modelhost.ChatPackage, appsBytes(pin.Bundle.Size)), Cause: err}
	}
	downloaded := modelHostEngineDownloadPath(home, pin)
	if verifyModelHostPinnedArchive(ctx, downloaded, pin.Bundle) == nil {
		return downloaded, nil
	}
	if err = setup.FetchEnginePackage(ctx, modelHostEngineTransfer(), pkg.Download, downloaded); err == nil {
		err = verifyModelHostPinnedArchive(ctx, downloaded, pin.Bundle)
	}
	if err != nil {
		log.Printf("model hosting: downloading %s from %s: %v", pin.Bundle.Name, pkg.Download.URL, err)
		return "", &setup.EngineMissing{Sentence: setup.EngineNotDownloaded(pkg.Title, appsBytes(pkg.Download.Bytes)), Cause: err}
	}
	return downloaded, nil
}

// modelHostEngineDownloadPath is where a downloaded chat engine archive is
// kept: the model host's state folder, under engine-downloads.
func modelHostEngineDownloadPath(home setup.Home, pin modelHostPin) string {
	return filepath.Join(modelHostProviderState(home), "engine-downloads", pin.Bundle.Name)
}
