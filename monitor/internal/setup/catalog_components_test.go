package setup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The core installer carries no catalog component (owner 2026-11-28,
// CORE-INSTALLER-NO-CATALOG-COMPONENTS). installer/catalog_components.json
// is the list the core packagers and their checks refuse
// (installer/catalog_components.py). It is the compiled catalog: its app
// choices, and each engine choice's provider name with its program
// (catalogEngineProgram).
func TestCatalogComponentsRosterMatchesCatalog(t *testing.T) {
	raw, err := os.ReadFile(privateInput(t, "..", "..", "..", "installer", "catalog_components.json"))
	if err != nil {
		t.Fatal(err)
	}
	type provider struct {
		Name    string `json:"name"`
		Program string `json:"program"`
	}
	var roster struct {
		Apps      []string   `json:"apps"`
		Providers []provider `json:"providers"`
	}
	if err := json.Unmarshal(raw, &roster); err != nil {
		t.Fatal(err)
	}
	var apps []string
	var providers []provider
	for _, choice := range compiledCatalog().Choices {
		if choice.Application {
			apps = append(apps, string(choice.ID))
		}
		if choice.Host == "" {
			continue
		}
		program := catalogEngineProgram(choice)
		if program == "" {
			t.Fatalf("catalog engine %s names provider %s, which neither its own installer nor a product component ships", choice.ID, choice.Host)
		}
		providers = append(providers, provider{Name: choice.Host, Program: program})
	}
	slices.Sort(apps)
	slices.SortFunc(providers, func(a, b provider) int { return strings.Compare(a.Name, b.Name) })
	if !slices.Equal(roster.Apps, apps) || !slices.Equal(roster.Providers, providers) {
		t.Fatalf("installer/catalog_components.json = %+v %+v; the compiled catalog has apps %v and providers %+v",
			roster.Apps, roster.Providers, apps, providers)
	}
}

// catalogEngineProgram is the provider program of a catalog engine: the
// program its own installer places (installer/engines/engines.tsv), else the
// program a product component row ships it in.
func catalogEngineProgram(choice Choice) string {
	if installer, ok := product.EngineInstallerOf(string(choice.ID)); ok && installer.Program != "" {
		return strings.TrimSuffix(installer.Program, ".exe")
	}
	for _, component := range product.ProviderComponents() {
		if slices.Contains(component.Names, choice.Host) {
			return component.Program
		}
	}
	return ""
}

// Each engine's own installer (installer/engines/engines.tsv) installs the
// program the Panel looks for, under the title the Panel's sentence names,
// and the shared installer table carries its row:
// the release page "Get engine" opens and the oldest core it installs on.
func TestEngineInstallersMatchTheAdaptersSetupReads(t *testing.T) {
	raw, err := os.ReadFile(privateInput(t, "..", "..", "..", "installer", "engines", "engines.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	// The shipped engines.
	programs := map[AppID]string{}
	for _, choice := range compiledCatalog().Choices {
		if program := catalogEngineProgram(choice); choice.Host != "" && program != "" {
			programs[choice.ID] = program + ".exe"
		}
	}
	seen := map[AppID]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "id\t") {
			continue
		}
		var fields []string
		for _, field := range strings.Split(line, "\t") {
			if field != "" {
				fields = append(fields, field)
			}
		}
		if len(fields) != 12 {
			t.Fatalf("engines.tsv row %q has %d fields", line, len(fields))
		}
		engine := AppID(fields[0])
		if want, ok := programs[engine]; !ok || fields[3] != want || fields[1] != engineFeatureTitle(engine) || engineProgram(engine) != want {
			t.Fatalf("engines.tsv row %q: Setup reads %q titled %q", line, want, engineFeatureTitle(engine))
		}
		row := EngineInstaller{Title: fields[1], Program: fields[3], Download: fields[9], MinCore: fields[10], Upgrade: fields[8], Offers: fields[11] != "-"}
		if got, ok := EngineInstallerOf(engine); !ok || got != row {
			t.Fatalf("the Panel's table has %+v for %s; engines.tsv has %+v (py -3.12 installer/engines/build_engine.py --panel)", got, engine, row)
		}
		seen[engine] = true
	}
	if len(seen) != len(programs) || len(product.EngineInstallers()) != len(programs) {
		t.Fatalf("engines.tsv installs %v; Setup reads adapters for %v", seen, programs)
	}
}

// A missing adapter's status names its own installer and carries the release
// page that publishes it; an installed one carries none.
func TestAMissingAdapterCarriesItsInstallerDownload(t *testing.T) {
	for _, engine := range []AppID{SelectionEngine, PyTorch} {
		installer, _ := EngineInstallerOf(engine)
		missing := withEngineDownload(engine, FeatureStatus{Reason: adapterRestoreSentence(installer.Title)})
		if missing.Download != installer.Download || !strings.HasPrefix(missing.Download, "https://github.com/openabstractions/abstraction-provider-") {
			t.Fatalf("%s missing adapter = %+v", engine, missing)
		}
		if present := withEngineDownload(engine, FeatureStatus{Available: true, Installed: true}); present.Download != "" {
			t.Fatalf("%s installed adapter = %+v", engine, present)
		}
		if elsewhere := withEngineDownload(engine, FeatureStatus{Reason: "Open the installed OpenAbstractions Panel to use " + installer.Title}); elsewhere.Download != "" {
			t.Fatalf("%s outside the installed Panel = %+v", engine, elsewhere)
		}
	}
	runner := NewRunner(Journal{Path: filepath.Join(t.TempDir(), "plan.json")}, nil)
	runner.featureCheck = func() (FeatureStatus, error) { return FeatureStatus{}, nil }
	status, err := runner.AddEngineFeature(context.Background(), SelectionEngine)
	installer, _ := EngineInstallerOf(SelectionEngine)
	if err == nil || status.Download != installer.Download {
		t.Fatalf("AddEngineFeature for a missing Lemonade = %+v, %v", status, err)
	}
}

func TestPreviewCoreNamesTheMissingEngineWithoutADownload(t *testing.T) {
	saved := previewCore
	t.Cleanup(func() { previewCore = saved })
	previewCore = "1"

	for _, engine := range []AppID{SelectionEngine, PyTorch} {
		installer, ok := EngineInstallerOf(engine)
		if !ok {
			t.Fatalf("%s installer is missing from the shared roster", engine)
		}
		reason := adapterRestoreSentence(installer.Title)
		status := withEngineDownload(engine, FeatureStatus{Reason: reason, Download: installer.Download})
		if status.Reason != reason || status.Download != "" {
			t.Fatalf("%s preview adapter = %+v", engine, status)
		}
	}

	runner := NewRunner(Journal{Path: filepath.Join(t.TempDir(), "plan.json")}, nil)
	runner.featureCheck = func() (FeatureStatus, error) { return FeatureStatus{}, nil }
	status, err := runner.AddEngineFeature(context.Background(), SelectionEngine)
	if err == nil || status.Reason != "Install OpenAbstractions for Lemonade Image from its own installer." || status.Download != "" {
		t.Fatalf("AddEngineFeature for a missing preview Lemonade = %+v, %v", status, err)
	}
}
