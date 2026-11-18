package product

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	engine "github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// packageTitleReadLimit bounds each oa-engine.json and declaration.json read
// for a title.
const packageTitleReadLimit = 1 << 20

// packageTitleRead is one package root's provider titles for the size and
// modification time of its manifest and declaration.
type packageTitleRead struct {
	manifestSize, declarationSize int64
	manifestMod, declarationMod   time.Time
	titles                        map[string]string
}

// packageTitleReads holds the last read of each package root by path.
var packageTitleReads sync.Map

// packageTitleFolders are the tools folders whose engines folder holds the
// package roots a title is read from. Tests replace it.
var packageTitleFolders = InstallFolders

// installedPackageTitle is the title the installed engine package that
// declares provider gives in its oa-engine.json, "" when no package root
// declares it with a title. A title is display data and grants nothing.
func installedPackageTitle(provider string) string {
	if provider == "" {
		return ""
	}
	for _, tools := range packageTitleFolders() {
		engines := filepath.Join(tools, "engines")
		entries, err := os.ReadDir(engines)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			if title := packageRootTitles(filepath.Join(engines, entry.Name()))[provider]; title != "" {
				return title
			}
		}
	}
	return ""
}

// packageRootTitles maps each provider name root's declaration.json declares
// to the title its oa-engine.json gives. A root without both files, or with
// no title, maps nothing; a file that does not decode writes a log line once
// per change.
func packageRootTitles(root string) map[string]string {
	manifestPath := filepath.Join(root, "oa-engine.json")
	declarationPath := filepath.Join(root, "declaration.json")
	mi, err := os.Stat(manifestPath)
	if err != nil {
		return nil
	}
	di, err := os.Stat(declarationPath)
	if err != nil {
		return nil
	}
	if v, ok := packageTitleReads.Load(root); ok {
		read := v.(packageTitleRead)
		if read.manifestSize == mi.Size() && read.manifestMod.Equal(mi.ModTime()) &&
			read.declarationSize == di.Size() && read.declarationMod.Equal(di.ModTime()) {
			return read.titles
		}
	}
	read := packageTitleRead{manifestSize: mi.Size(), manifestMod: mi.ModTime(), declarationSize: di.Size(), declarationMod: di.ModTime()}
	read.titles = decodePackageTitles(root, manifestPath, declarationPath)
	packageTitleReads.Store(root, read)
	return read.titles
}

func decodePackageTitles(root, manifestPath, declarationPath string) map[string]string {
	raw, err := readTitleFile(manifestPath)
	if err != nil {
		slog.Warn("product: an engine package's manifest is unreadable", "package", filepath.Base(root), "error", err)
		return nil
	}
	manifest, err := engine.Decode(raw)
	if err != nil {
		slog.Warn("product: an engine package's manifest gives no title", "package", filepath.Base(root), "error", err)
		return nil
	}
	title := strings.TrimSpace(manifest.Title)
	if title == "" {
		return nil
	}
	raw, err = readTitleFile(declarationPath)
	if err != nil {
		slog.Warn("product: an engine package's declaration is unreadable", "package", filepath.Base(root), "error", err)
		return nil
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		slog.Warn("product: an engine package's declaration names no provider", "package", filepath.Base(root), "error", err)
		return nil
	}
	titles := make(map[string]string, len(spec.Providers))
	for _, p := range spec.Providers {
		if p.Name != "" {
			titles[p.Name] = title
		}
	}
	return titles
}

func readTitleFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, packageTitleReadLimit))
}

// ReadNoInstalledPackages makes engine package titles and picture ranks read
// no installed folder. A package's tests call it from TestMain, so no test
// reads the product installed on the machine.
func ReadNoInstalledPackages() {
	packageTitleFolders = func() []string { return nil }
}
