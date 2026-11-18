package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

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
	absent := client.NewVerified(listen.Endpoint(fmt.Sprintf("absent-setup-inspection-%d", time.Now().UnixNano())), listen.ServerExpectation{Principal: principal, Program: exe})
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
		return id == setup.Lemonade, false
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
	apps := read(t, "integrations", "", 3)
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
			return row.ID == setup.Lemonade && row.Adapter != nil && *row.Adapter == installed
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
