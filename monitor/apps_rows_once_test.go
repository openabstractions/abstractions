package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
	logging "github.com/openabstractions/abstraction-logging/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Tests read no integration check or update record of this PC.
func init() {
	appIntegrationUpdates = func(*servicePanel, context.Context) []setup.IntegrationMaintenance { return nil }
	integrationUpdateTries = func(*servicePanel, context.Context) map[string]integrationUpdateTry { return nil }
}

// An app shows once under Your apps, also when the runtime reports it under
// two names. Add more leaves out what is not released yet. A row whose
// integration update waits for the app says so; one that could not update
// says so with Try again.
func TestAppsListShowsAnAppOnceAndItsIntegrationUpdate(t *testing.T) {
	listPath := filepath.Join(t.TempDir(), releases.InstalledTableName)
	savedPath, savedStates, savedUpdates := appCatalogPath, appStates, appIntegrationUpdates
	t.Cleanup(func() { appCatalogPath, appStates, appIntegrationUpdates = savedPath, savedStates, savedUpdates })
	appCatalogPath = func() (string, error) { return listPath, nil }
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) {
		return []applications.ApplicationConnection{
			{Application: "example.one", Title: "One", State: applications.ConnectionStateConnected, Running: true},
			{Application: "example.one", Title: "One", State: applications.ConnectionStateConnected},
			{Application: "example.two", Title: "Two", State: applications.ConnectionStateConnected},
		}, nil
	}
	target := &setup.IntegrationRelease{Version: "0.9.2"}
	appIntegrationUpdates = func(*servicePanel, context.Context) []setup.IntegrationMaintenance {
		return []setup.IntegrationMaintenance{{App: "example.one", NeedsUpdate: true, Target: target}, {App: "example.two", NeedsUpdate: true, Target: target}}
	}
	if err := os.WriteFile(listPath, catalogDoc(`{"serial":1,"entries":[
	 {"application":"example.later","title":"Later","needs":"Not released yet"},
	 {"application":"example.soon","title":"Soon"},
	 {"application":"example.ready","title":"Ready","download":"https://example.test/r","installer_url":"https://example.test/r.exe"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := downloadsRequest(t, (&servicePanel{}).handler("test-key"), "GET", "/apps/rows", "")
	var page appsRowsPage
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	if len(page.Yours) != 2 {
		t.Fatalf("Your apps: %+v", page.Yours)
	}
	if one := page.Yours[0]; one.Note != "Updates when you close One." || one.Button != "" {
		t.Errorf("a running app's waiting update: %+v", one)
	}
	if two := page.Yours[1]; two.Line == "Couldn't update OpenAbstractions for Two." || two.Button != "Update" || two.Act != "update" ||
		two.Note != "An update of OpenAbstractions for Two is available." {
		t.Errorf("an update not tried yet reads as available: %+v", two)
	}
	if len(page.More) != 1 || page.More[0].Application != "example.ready" {
		t.Errorf("Add more: %+v", page.More)
	}
}

// readIntegrationUpdateTries is the production read the init above stubs.
var readIntegrationUpdateTries = integrationUpdateTries

// updateRuntime hosts a runtime whose history is the file at path and
// returns a logger that writes through it, as the update pass does, and the
// runtime's stop.
func updateRuntime(t *testing.T, path string) (*slog.Logger, func()) {
	t.Helper()
	sink, err := logstore.OpenFileSink(path)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := ""
	stop := panelConfigRuntimeWith(t, func(o *host.Options) { o.Sink = sink; endpoint = o.Endpoint })
	principal, _, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(logging.NewDefaultHandler(&logging.Options{Program: "OpenAbstractions Setup",
		Machine: client.NewVerified(endpoint, listen.ServerExpectation{Principal: principal, Program: selfExe(t)})}))
	return logger, func() { stop(); sink.Close() }
}

// The row of an integration says what is true after a core update: an
// update not tried yet is available with Update; one whose try failed reads
// Couldn't update with the recorded reason and Try again; a try of another
// release, or a successful one, is no failure; an installed release with no
// newer one on this PC keeps its Connected line. The tries are records in
// the common log, read back through the logging reader, and hold after the
// Panel and the runtime start again.
func TestAppsRowSaysWhatIsTrueAfterAnUpdate(t *testing.T) {
	own(t)
	history := filepath.Join(t.TempDir(), "history", "records.jsonl")
	if err := os.MkdirAll(filepath.Dir(history), 0o700); err != nil {
		t.Fatal(err)
	}
	logger, stop := updateRuntime(t, history)
	savedStates, savedUpdates, savedTries, savedLogger := appStates, appIntegrationUpdates, integrationUpdateTries, integrationUpdateLogger
	t.Cleanup(func() {
		appStates, appIntegrationUpdates, integrationUpdateTries, integrationUpdateLogger = savedStates, savedUpdates, savedTries, savedLogger
	})
	integrationUpdateTries, integrationUpdateLogger = readIntegrationUpdateTries, func() *slog.Logger { return logger }
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) {
		return []applications.ApplicationConnection{
			{Application: "oa-claude-integration", Title: "Claude", State: applications.ConnectionStateConnected},
			{Application: "oa-codex-integration", Title: "Codex", State: applications.ConnectionStateConnected},
			{Application: "oa-opencode-integration", Title: "OpenCode", State: applications.ConnectionStateConnected},
		}, nil
	}
	claude := &setup.IntegrationRelease{UpgradeCode: "{BAAABF68-5FF6-5ED0-8742-7BDF0223D0FB}", Version: "0.9.1", ProductCode: "{11111111-1111-1111-1111-111111111111}"}
	codex := &setup.IntegrationRelease{UpgradeCode: "{746FC953-DDD3-5F2A-983D-DCC39A4A4CF2}", Version: "0.9.1", ProductCode: "{22222222-2222-2222-2222-222222222222}"}
	appIntegrationUpdates = func(*servicePanel, context.Context) []setup.IntegrationMaintenance {
		return []setup.IntegrationMaintenance{
			{App: "oa-claude-integration", Rebuild: true, Target: claude},
			{App: "oa-codex-integration", Rebuild: true, Target: codex},
			{App: "oa-opencode-integration", NeedsUpdate: true},
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), testWait(t))
	defer cancel()
	p := newTestPanel(t)
	rows := func() map[string]appsRow {
		t.Helper()
		r := downloadsRequest(t, p.handler("test-key"), "GET", "/apps/rows", "")
		var page appsRowsPage
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil {
			t.Fatalf("%d %s", r.Code, r.Body)
		}
		found := map[string]appsRow{}
		for _, row := range page.Yours {
			found[row.Application] = row
		}
		return found
	}
	// settle reads the rows until done accepts them; records arrive in the
	// history after the handler delivers them. The history has no change
	// signal, so settle reads it again every historyReread until ctx ends.
	settle := func(what string, done func(map[string]appsRow) bool) map[string]appsRow {
		t.Helper()
		for {
			got := rows()
			if done(got) {
				return got
			}
			select {
			case <-ctx.Done():
				t.Fatalf("%s: %+v", what, got)
			case <-time.After(historyReread):
			}
		}
	}

	// No try yet.
	for app, row := range rows() {
		if strings.HasPrefix(row.Line, "Couldn't") || row.Tone == "bad" {
			t.Errorf("%s reads as failed before any try: %+v", app, row)
		}
	}
	if row := rows()["oa-opencode-integration"]; row.Button != "" || !strings.Contains(row.Note, "no newer release") {
		t.Errorf("an installed release with no newer one on this PC: %+v", row)
	}

	// A package neither beside Setup nor downloadable, such as offline, and
	// an app that was open are no tries. The pass tried Claude and failed,
	// and updated Codex to another build.
	recordIntegrationUpdateTries(ctx, []setup.IntegrationMaintenance{
		{Target: claude, NeedsUpdate: true, Err: fmt.Errorf("%w dial tcp: no route", setup.ErrIntegrationPackageUnavailable)},
		{Target: codex, Err: setup.ErrDesktopIntegrationRunning}})
	recordIntegrationUpdateTries(ctx, []setup.IntegrationMaintenance{
		{Target: claude, NeedsUpdate: true, Err: errors.New("Windows Installer ended with 1603.")},
		{Target: &setup.IntegrationRelease{UpgradeCode: codex.UpgradeCode, ProductCode: "{33333333-3333-3333-3333-333333333333}"}, Updated: true},
	})
	failed := func(got map[string]appsRow) bool {
		row := got["oa-claude-integration"]
		return row.Line == "Couldn't update OpenAbstractions for Claude." && row.Button == "Try again" &&
			row.Note == "The update did not finish: Windows Installer ended with 1603."
	}
	got := settle("a failed try", failed)
	if row := got["oa-codex-integration"]; row.Tone == "bad" || row.Button != "Update" {
		t.Errorf("a try of another release is no failure of this one: %+v", row)
	}

	// A new Panel, then a new runtime over the same history, read the same.
	p = newTestPanel(t)
	settle("after the Panel starts again", failed)
	stop()
	logger, stop = updateRuntime(t, history)
	defer stop()
	p = newTestPanel(t)
	settle("after the runtime starts again", failed)

	// The next try of Claude succeeds.
	recordIntegrationUpdateTries(ctx, []setup.IntegrationMaintenance{{Target: claude, Updated: true}})
	settle("a successful try", func(got map[string]appsRow) bool {
		row := got["oa-claude-integration"]
		return row.Tone != "bad" && row.Button == "Update"
	})
}

// historyReread is how often settle reads the history again; the test's
// deadline bounds the wait.
const historyReread = 20 * time.Millisecond
