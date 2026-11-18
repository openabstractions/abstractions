package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

func TestSetupInspectionReadsFixedNativeViews(t *testing.T) {
	own(t)
	principal, _, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	absent := client.NewVerified(listen.Endpoint(fixtureName("absent-setup-inspection")), listen.ServerExpectation{Principal: principal, Program: exe})
	priorMachine := panelMachine
	panelMachine = func() *facade.Machine { return absent }
	t.Cleanup(func() { panelMachine = priorMachine })
	stubOverviewMachine(t)
	stubEnrolled(t)
	priorListen := panelListen
	priorAdapter, priorEngine := setupEngineAdapter, setupInstalledEngineOverview
	t.Cleanup(func() {
		panelListen = priorListen
		setupEngineAdapter, setupInstalledEngineOverview = priorAdapter, priorEngine
	})
	panelListen = func(string, string) (net.Listener, error) {
		t.Fatal("an in-process Setup view attempted to bind a listener")
		return nil, nil
	}
	installed := setup.FeatureStatus{Available: true, Installed: true}
	setupEngineAdapter = func(setup.AppID) (setup.FeatureStatus, error) { return installed, nil }
	setupInstalledEngineOverview = func(_ context.Context, _ setup.Journal, id setup.AppID) (bool, bool) {
		return id == setup.SelectionEngine, false
	}
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	panel := &servicePanel{setupJournal: &journal, setupFeatureCheck: func() (setup.FeatureStatus, error) { return installed, nil }}
	var output bytes.Buffer
	read := func(t *testing.T, view, engine string, routes int) map[string]json.RawMessage {
		t.Helper()
		output.Reset()
		if err := inspectInstalledSetup(t.Context(), &output, panel, view, engine); err != nil {
			t.Fatal(err)
		}
		var result map[string]json.RawMessage
		if err := json.Unmarshal(output.Bytes(), &result); err != nil || len(result) != routes {
			t.Fatalf("%s readback %q: %v", view, output.Bytes(), err)
		}
		return result
	}
	// The Panel runs from an installation whose catalog folder holds the
	// list an earlier core wrote and no integrations table: its Setup works
	// from the build's rows.
	install := filepath.Join(t.TempDir(), "OpenAbstractions")
	panelExe := filepath.Join(install, "tools", "Abstraction Panel.exe")
	if err := os.MkdirAll(filepath.Join(install, "catalog"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, "catalog", "apps.json"), []byte(`{"serial": 9001, "entries": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(setup.InstalledIntegrationRowsAt(panelExe))
	releaseRows := func(t *testing.T, result map[string]json.RawMessage) []string {
		t.Helper()
		var table struct {
			Integrations []struct{ App, Version, File string } `json:"integrations"`
		}
		if err := json.Unmarshal(result["/setup/integration-releases"], &table); err != nil {
			t.Fatal(err)
		}
		var rows []string
		for _, row := range table.Integrations {
			rows = append(rows, row.App+" "+row.Version+" "+row.File)
		}
		return rows
	}
	// The app packages are Windows packages: elsewhere Setup's table is empty,
	// also beside a table some installation holds.
	windowsPackages := runtime.GOOS == "windows" && runtime.GOARCH == "amd64"
	embedded := releaseRows(t, read(t, "integrations", "", 5))
	if (len(embedded) != 0) != windowsPackages || slices.Contains(embedded, "claude 9.9.9 OpenAbstractions-for-Claude-9.9.9.msi") {
		t.Fatalf("rows without an installed table: %v", embedded)
	}
	core, err := setup.ReleaseVersion()
	if err != nil {
		t.Fatal(err)
	}
	table := `{"release_tag": "v` + core + `", "integrations": [{"upgrade_code": "{BAAABF68-5FF6-5ED0-8742-7BDF0223D0FB}",
		"app": "claude", "version": "9.9.9", "min_core": "` + core + `", "title": "Claude", "file": "OpenAbstractions-for-Claude-9.9.9.msi",
		"sha256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bytes": 1000,
		"product_code": "{11111111-2222-3333-4444-555555555555}"}]}`
	if err := os.WriteFile(filepath.Join(install, "catalog", "releases.json"), []byte(table), 0o644); err != nil {
		t.Fatal(err)
	}
	var installedRows []string
	if windowsPackages {
		installedRows = []string{"claude 9.9.9 OpenAbstractions-for-Claude-9.9.9.msi"}
	}
	if got := releaseRows(t, read(t, "integrations", "", 5)); !slices.Equal(got, installedRows) {
		t.Fatalf("rows with the installed table: %v", got)
	}
	apps := read(t, "integrations", "", 5)
	var catalog setup.Catalog
	if err := json.Unmarshal(apps["/setup/catalog"], &catalog); err != nil || len(catalog.Choices) == 0 {
		t.Fatalf("Catalog: %v, %v", catalog.Choices, err)
	}
	var integrations struct {
		Integrations []setupIntegration `json:"integrations"`
	}
	if err := json.Unmarshal(apps["/setup/integrations"], &integrations); err != nil ||
		!slices.ContainsFunc(integrations.Integrations, func(row setupIntegration) bool { return row.ID == "claude" }) {
		t.Fatalf("integration rows: %+v, %v", integrations, err)
	}
	setupOverviewStep = func(*servicePanel, context.Context) setup.StepState {
		t.Fatal("the fixed component read entered the full Setup overview")
		return setup.StepState{}
	}
	component := read(t, "component", "lemonade", 2)
	var feature setup.FeatureStatus
	if err := json.Unmarshal(component["/setup/feature?engine=lemonade"], &feature); err != nil || feature != installed {
		t.Fatalf("Lemonade feature: %+v, %v", feature, err)
	}
	var overview struct {
		Engines []setupEngine `json:"engines"`
	}
	if err := json.Unmarshal(component["/setup/overview"], &overview); err != nil ||
		!slices.ContainsFunc(overview.Engines, func(row setupEngine) bool {
			return row.ID == setup.SelectionEngine && row.Adapter != nil && *row.Adapter == installed
		}) {
		t.Fatalf("Engines rows: %+v, %v", overview, err)
	}
	for _, refusal := range [][2]string{{"/setup/install", ""}, {"integrations", "lemonade"}, {"component", ""}, {"component", "lemonade&route=install"}} {
		output.Reset()
		if err := inspectInstalledSetup(t.Context(), &output, panel, refusal[0], refusal[1]); err == nil || output.Len() != 0 {
			t.Fatalf("unowned Setup view %q returned %q, %v", refusal, &output, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := inspectInstalledSetup(ctx, &output, panel, "integrations", ""); err != context.Canceled || output.Len() != 0 {
		t.Fatalf("canceled read returned %q, %v", &output, err)
	}
}
