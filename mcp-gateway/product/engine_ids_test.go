package product

import (
	"runtime"
	"strings"
	"testing"

	engine "github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// TestEngineForIDFindsOnePackageAndRefusesTwo resolves an offer's engine id
// to the one package listing it for the platform, leaves an id nobody lists
// not gettable, and refuses two packages listing one id with both names.
func TestEngineForIDFindsOnePackageAndRefusesTwo(t *testing.T) {
	pkg := func(name, os string, ids ...string) *engine.EngineManifest {
		return &engine.EngineManifest{Name: name, EngineIDs: ids, Builds: []engine.EngineBuild{{OS: os, Arch: "x64"}}}
	}
	catalog := map[string]*engine.EngineManifest{
		"sd":        pkg("lemonade-stable-diffusion.cpp", "windows", "sdcpp"),
		"kokoros-a": pkg("lemonade-kokoros", "windows", "kokoros"),
		"kokoros-b": pkg("other-kokoros", "windows", "kokoros"),
		"sd-linux":  pkg("linux-sd", "linux", "sdcpp"),
	}
	id, m, err := engineForID(catalog, "sdcpp", "windows", "amd64")
	if err != nil || id != "sd" || m.Name != "lemonade-stable-diffusion.cpp" {
		t.Fatalf("sdcpp: %q %v %v", id, m, err)
	}
	if _, _, err := engineForID(catalog, "whispercpp", "windows", "amd64"); err == nil || !strings.Contains(err.Error(), "no engine package provides the engine whispercpp") {
		t.Fatalf("unlisted id: %v", err)
	}
	_, _, err = engineForID(catalog, "kokoros", "windows", "amd64")
	if err == nil || !strings.Contains(err.Error(), "lemonade-kokoros") || !strings.Contains(err.Error(), "other-kokoros") {
		t.Fatalf("two packages: %v", err)
	}
	if _, _, err := CatalogEngineForID("no-such-engine"); err == nil {
		t.Fatal("the catalog provided an unknown engine")
	}
}

// TestCatalogEngineForIDFindsLemonadeSDCpp looks up sdcpp through the
// generated catalog: the Lemonade stable-diffusion.cpp backend package.
func TestCatalogEngineForIDFindsLemonadeSDCpp(t *testing.T) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("the catalog's backend packages build for windows/x64 only")
	}
	id, m, err := CatalogEngineForID("sdcpp")
	if err != nil || id != "lemonade-stable-diffusion.cpp" || m.Name != id {
		t.Fatalf("sdcpp: %q %v", id, err)
	}
}
