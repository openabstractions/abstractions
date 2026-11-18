package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	jobwire "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

func TestSetupStepsPublishTheirExactActivityResults(t *testing.T) {
	own(t)
	panelLoggingRuntime(t, nil)
	p := newTestPanel(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	p.setupActionMu.Lock()
	stepID := p.startPackageStep("desktop-integration", "repair", "repair panic", time.Minute, false, nil,
		func(context.Context, func(int, int)) error { return nil },
		func(context.Context, error, *setupOutcome) {})
	p.setupActionMu.Lock()
	p.setupActionMu.Unlock()

	var nextID string
	err := p.runSetupAction(ctx, "modelhost", "advance", func() (setup.Status, error) {
		nextID = p.setupActionsNow()["modelhost"].StepID
		return setup.Status{}, context.Canceled
	})
	if !errors.Is(err, context.Canceled) || nextID == "" || stepID == "" || stepID == nextID {
		t.Fatalf("package and synchronous step identities %q %q, %v", stepID, nextID, err)
	}
	var uncertainID string
	if err := p.runSetupAction(ctx, "modelhost", "recover", func() (setup.Status, error) {
		uncertainID = p.setupActionsNow()["modelhost"].StepID
		return setup.Status{Components: []setup.ComponentStatus{{ID: "modelhost", Effect: setup.Effect{Phase: setup.Uncertain}}}}, nil
	}); err != nil {
		t.Fatalf("the uncertain status changed the runner error: %v", err)
	}
	var panicID string
	func() {
		defer func() {
			if got := recover(); got != "fixture panic" {
				t.Errorf("Setup changed the panic seen by the request owner: %v", got)
			}
		}()
		_ = p.runSetupAction(ctx, "modelhost", "retry", func() (setup.Status, error) {
			panicID = p.setupActionsNow()["modelhost"].StepID
			panic("fixture panic")
		})
	}()
	p.log.close(ctx)
	reader, err := panelMachine().ResolveLoggingReader(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	page, err := reader.WithContext(ctx).Read("", 256, 65536)
	if err != nil || page.Outcome != wire.PageOutcomePage || !page.AtEnd {
		t.Fatalf("Activity: %s, %v", page.Outcome, err)
	}
	want := []struct {
		message string
		attrs   map[string]string
	}{
		{"setup step accepted", map[string]string{"setup_step": stepID, "action": "repair", "component": "desktop-integration"}},
		{"setup step ended", map[string]string{"setup_step": stepID, "outcome": "succeeded"}},
		{"setup step accepted", map[string]string{"setup_step": nextID, "action": "advance", "component": "modelhost"}},
		{"setup step ended", map[string]string{"setup_step": nextID, "outcome": "cancelled"}},
		{"setup step accepted", map[string]string{"setup_step": uncertainID, "action": "recover", "component": "modelhost"}},
		{"setup step ended", map[string]string{"setup_step": uncertainID, "outcome": "failed"}},
		{"setup step accepted", map[string]string{"setup_step": panicID, "action": "retry", "component": "modelhost"}},
		{"setup step ended", map[string]string{"setup_step": panicID, "outcome": "failed"}},
	}
	var got []wire.Record
	for _, record := range page.Records {
		if record.Msg == "setup step accepted" || record.Msg == "setup step ended" {
			got = append(got, record)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("milestones %+v", got)
	}
	for i, record := range got {
		if record.Msg != want[i].message || record.Level != wire.LevelInfo || !maps.Equal(record.Attrs, want[i].attrs) {
			t.Errorf("milestone %d = %+v, want %+v at INFO", i, record, want[i])
		}
	}
}

type terminalSetupTransfer struct {
	panelTransfer
	state string
}

func (f *terminalSetupTransfer) Observe(context.Context, setup.WorkIdentity) (setup.TransferObservation, error) {
	return setup.TransferObservation{State: f.state, Failure: "fixture transfer did not complete"}, nil
}

func TestSetupAdvanceRecordsTerminalTransferWithSuccessfulHTTPStatus(t *testing.T) {
	requirePinnedPlatform(t)
	const adapterFixture = "OA_TEST_SETUP_ACTIVITY_PANEL"
	if os.Getenv(adapterFixture) == "" {
		// Setup's existing feature check looks for the adapter beside the
		// installed Panel. Use an isolated tools folder; the fixture never
		// installs or launches the adapter.
		tools := filepath.Join(t.TempDir(), "tools")
		writePanelFixture(t, filepath.Join(tools, "pytorchd.exe"))
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		source, err := os.Open(self)
		if err != nil {
			t.Fatal(err)
		}
		defer source.Close()
		panel := filepath.Join(tools, "Abstraction Panel.exe")
		target, err := os.Create(panel)
		if err != nil {
			t.Fatal(err)
		}
		_, copyErr := io.Copy(target, source)
		if closeErr := target.Close(); copyErr != nil || closeErr != nil {
			t.Fatalf("copy native Panel fixture: %v %v", copyErr, closeErr)
		}
		cmd := exec.CommandContext(t.Context(), panel, "-test.run=^TestSetupAdvanceRecordsTerminalTransferWithSuccessfulHTTPStatus$")
		cmd.Env = append(os.Environ(), adapterFixture+"=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("native Panel fixture: %v\n%s", err, output)
		}
		return
	}
	for _, tc := range []struct {
		state, outcome string
	}{
		{jobwire.WorkStateFailed.String(), "failed"},
		{jobwire.WorkStateCancelled.String(), "cancelled"},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			own(t)
			panelLoggingRuntime(t, nil)
			pins, _ := standInApps(t)
			journal := standInJournal(t, pins)
			plan, err := journal.Catalog().Plan([]setup.AppID{setup.PyTorch})
			if err != nil || !plan.Preparable {
				t.Fatalf("reviewed runner fixture: %+v, %v", plan.Blockers, err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			state, err := journal.SavePlan(ctx, plan)
			if err != nil {
				t.Fatal(err)
			}
			p := newTestPanel(t)
			const component = "pytorch-engine"
			transfer := &terminalSetupTransfer{state: tc.state}
			p.setupJournal, p.setupTransfer = &journal, transfer
			work, err := transfer.Reserve(ctx, setup.PinnedDownload{}, "existing-request")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := journal.Update(ctx, plan.ID, component, state.Effects[component], setup.Effect{Phase: setup.Requested, Work: &work}); err != nil {
				t.Fatal(err)
			}
			call := installHandlerFor(p.handler("setup-test-key"))
			result := call("POST", "/setup/advance", `{"plan_id":"`+plan.ID+`","component_id":"`+component+`"}`)
			var status setupPanelStatus
			if result.Code != http.StatusOK || json.Unmarshal(result.Body.Bytes(), &status) != nil {
				t.Fatalf("advance HTTP result %d %s", result.Code, result.Body.String())
			}
			state, err = journal.Load(ctx)
			if err != nil || state.Effects[component].Phase != setup.Failed {
				t.Fatalf("actual terminal phase: %+v, %v", state.Effects[component], err)
			}
			p.log.close(ctx)
			reader, err := panelMachine().ResolveLoggingReader(ctx, facade.Requirements{Scope: facade.ScopeLocal})
			if err != nil {
				t.Fatal(err)
			}
			page, err := reader.WithContext(ctx).Read("", 256, 65536)
			if err != nil || page.Outcome != wire.PageOutcomePage || !page.AtEnd {
				t.Fatalf("Activity page %s %v", page.Outcome, err)
			}
			if len(page.Records) != 2 || page.Records[0].Msg != "setup step accepted" || page.Records[1].Msg != "setup step ended" ||
				page.Records[0].Attrs["setup_step"] == "" || page.Records[1].Attrs["setup_step"] != page.Records[0].Attrs["setup_step"] ||
				page.Records[1].Attrs["outcome"] != tc.outcome {
				t.Fatalf("terminal transfer Activity %+v", page.Records)
			}
		})
	}
}
