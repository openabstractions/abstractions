package product

import (
	"fmt"
	"runtime"
	"slices"
	"sort"

	engine "github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// CatalogEngineForID is the catalog engine package that lists engineID, a
// model offer's engine, among its engine_ids with a build for this
// platform: its engines.tsv id and its manifest. No package listing the id
// leaves the offer not gettable; two listing it is a catalog error. Each
// refusal names why.
func CatalogEngineForID(engineID string) (string, *engine.EngineManifest, error) {
	return engineForID(enginePackagesCatalog, engineID, runtime.GOOS, runtime.GOARCH)
}

func engineForID(catalog map[string]*engine.EngineManifest, engineID, goos, goarch string) (string, *engine.EngineManifest, error) {
	arch := goarch
	if arch == "amd64" {
		arch = "x64"
	}
	var ids []string
	for id, m := range catalog {
		if !slices.Contains(m.EngineIDs, engineID) {
			continue
		}
		if slices.ContainsFunc(m.Builds, func(b engine.EngineBuild) bool { return b.OS == goos && b.Arch == arch }) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	switch len(ids) {
	case 0:
		return "", nil, fmt.Errorf("no engine package provides the engine %s for %s/%s", engineID, goos, goarch)
	case 1:
		return ids[0], catalog[ids[0]], nil
	}
	return "", nil, fmt.Errorf("the engine packages %s and %s both provide the engine %s for %s/%s", catalog[ids[0]].Name, catalog[ids[1]].Name, engineID, goos, goarch)
}
