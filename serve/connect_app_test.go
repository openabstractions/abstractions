package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// standInIntegration answers the connection calls as an integration's
// instance does over a stand-in app's settings: the program the settings
// start, compared with the installed helper file.
type standInIntegration struct {
	mu       sync.Mutex
	helper   string
	settings string
	running  bool
	updates  int
	silent   bool
	unread   bool // the helper answers that it could not read the settings
	refuse   string // the reason word of a refused connection.update
}

func (s *standInIntegration) command(_ context.Context, _ string, tool string) (appmodel.CommandResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.silent {
		return appmodel.CommandResult{}, errors.New("the helper did not start")
	}
	if tool == integrationConnectionUpdate && s.refuse != "" {
		return appmodel.CommandResult{Outcome: appmodel.CommandOutcomeFailed, Reason: s.refuse}, nil
	}
	if tool == integrationConnectionUpdate {
		s.updates++
		s.settings = s.helper
	}
	return appmodel.CommandResult{Outcome: appmodel.CommandOutcomeApplied, Revision: "r1"}, nil
}

func (s *standInIntegration) host(context.Context, string) (hostFacts, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.silent {
		return hostFacts{}, errors.New("the helper did not start")
	}
	if s.unread {
		return hostFacts{}, errHelperUnchecked
	}
	f := hostFacts{Installed: true, Running: s.running, Connected: s.settings == s.helper}
	if !f.Connected {
		f.Detail = "The app's settings start " + s.settings + " in place of " + s.helper + "."
	}
	return f, nil
}

// connectAppRun registers one integration whose kept manifest offers the
// connection calls, through the runtime's composed rights and directory.
func connectAppRun(t *testing.T, settings string) (*removalRun, *applicationsHost, *standInIntegration) {
	t.Helper()
	run := newRemovalRun(t)
	if out := run.register("oa-codex-integration", "Codex"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	manifest, err := os.ReadFile(filepath.Join("testdata", "connect-app-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	run.d.mu.Lock()
	f := run.d.v3.files["oa-codex-integration"]
	f.Raw = manifest
	run.d.v3.files["oa-codex-integration"] = f
	run.d.mu.Unlock()
	stand := &standInIntegration{helper: `C:\Program Files\OpenAbstractions\integrations\oa-codex-integration\oa-codex-integration.exe`, settings: settings}
	return run, joinPressWork(t, &applicationsHost{directory: run.d, integrationCalls: stand}), stand
}

func connectionRowOf(t *testing.T, run *removalRun) applications.ApplicationConnection {
	t.Helper()
	page := run.d.observeConnections(t.Context(), run.panel, "", 0, func() error { return nil })
	for _, a := range page.Applications {
		if a.Application == "oa-codex-integration" {
			return a
		}
	}
	t.Fatalf("no row: %+v", page)
	return applications.ApplicationConnection{}
}

// The owner's PC: Codex's settings started an older helper file, and the
// row read connected from OpenAbstractions' record alone. Turn on writes
// the app's settings through the integration and the row reads connected
// only once the settings start the installed helper.
func TestTurnOnRunsTheIntegrationsUpdate(t *testing.T) {
	run, host, stand := connectAppRun(t, `C:\Users\person\AppData\Local\OpenAbstractions\old\oa-codex-integration.exe`)
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if stand.updates != 1 {
		t.Fatalf("the start check found an older helper and ran %d updates", stand.updates)
	}
	stand.settings = `C:\Users\person\AppData\Local\OpenAbstractions\old\oa-codex-integration.exe`
	if err := host.connectApp(t.Context(), run.d.owner, "oa-codex-integration", applications.ConnectedByTurnOn); err != nil {
		t.Fatal(err)
	}
	row := connectionRowOf(t, run)
	if stand.updates != 2 || row.State != applications.ConnectionStateConnected || row.ConnectedBy == nil || *row.ConnectedBy != applications.ConnectedByTurnOn || row.ConnectedAt == "" {
		t.Fatalf("after Turn on: %d updates, row %+v", stand.updates, row)
	}
}

// An app's own update rewrote its settings: the start check reads that,
// repairs them once with no question, and the row reads connected.
func TestStartRepairsSettingsTheAppRewrote(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	stand.settings = stand.helper
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if stand.updates != 0 || connectionRowOf(t, run).State != applications.ConnectionStateConnected {
		t.Fatalf("a connected app was rewritten: %d updates", stand.updates)
	}
	stand.settings = `C:\Program Files\Codex\resources\mcp.exe`
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); stand.updates != 1 || row.State != applications.ConnectionStateConnected {
		t.Fatalf("after the start check: %d updates, row %+v", stand.updates, row)
	}
}

// An app the person turned off stays off: the start check neither reads
// nor repairs its settings.
func TestStartRepairSkipsAnAppTurnedOff(t *testing.T) {
	run, host, stand := connectAppRun(t, `C:\Program Files\Codex\resources\mcp.exe`)
	if out := run.removeForPerson("oa-codex-integration"); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", out)
	}
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if stand.updates != 0 {
		t.Fatalf("the start check repaired an app turned off: %d updates", stand.updates)
	}
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateTurnedOff {
		t.Fatalf("row after the start check: %+v", row)
	}
}

// A helper that does not answer never reads as not connected: the row says
// it couldn't check, with the cause, and the last connection stands.
func TestAHelperThatDoesNotAnswerReadsCouldntCheck(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	if err := host.connectApp(t.Context(), run.d.owner, "oa-codex-integration", applications.ConnectedByInstall); err != nil {
		t.Fatal(err)
	}
	stand.silent = true
	if !host.checkedOnce("oa-codex-integration", "r1") {
		t.Fatal("a new registration was not checked")
	}
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	row := connectionRowOf(t, run)
	if row.State != applications.ConnectionStateCouldntCheck || !strings.Contains(row.Reason, "did not answer") {
		t.Fatalf("an unanswered check reads %+v", row)
	}
	// The next discovery pass checks the same registration again, and the
	// answer takes the line away.
	if !host.checkedOnce("oa-codex-integration", "r1") {
		t.Fatal("an unanswered check is never repeated")
	}
	stand.silent = false
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateConnected {
		t.Fatalf("after the helper answered: %+v", row)
	}
	if host.checkedOnce("oa-codex-integration", "r1") {
		t.Fatal("an answered check runs again")
	}
}

// A connection whose settings still do not start the helper after the
// update reads failed with the integration's own sentence.
func TestAFailedConnectionKeepsItsCause(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	stand.helper = `C:\a.exe`
	host.integrationCalls = &stuckIntegration{stand}
	if err := host.connectApp(t.Context(), run.d.owner, "oa-codex-integration", applications.ConnectedByTurnOn); err == nil {
		t.Fatal("a connection that changed nothing succeeded")
	}
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateFailed || !strings.Contains(row.Reason, "in place of") {
		t.Fatalf("row %+v", row)
	}
}

// stuckIntegration answers applied and leaves the settings as they were.
type stuckIntegration struct{ *standInIntegration }

func (s *stuckIntegration) command(context.Context, string, string) (appmodel.CommandResult, error) {
	return appmodel.CommandResult{Outcome: appmodel.CommandOutcomeApplied, Revision: "r1"}, nil
}

// The app was running when its settings were written: the row asks for a
// restart until the helper attaches from a chat, and both facts survive a
// runtime restart.
func TestRunningAppNeedsRestartUntilItsHelperAttaches(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	stand.running = true
	if err := host.connectApp(t.Context(), run.d.owner, "oa-codex-integration", applications.ConnectedByTurnOn); err != nil {
		t.Fatal(err)
	}
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateNeedsRestart {
		t.Fatalf("after an update while the app ran: %+v", row)
	}
	file := run.d.connections.file
	restart := func() {
		run.d.connections = appConnections{}
		run.d.connections.open(file)
		run.d.connections.update("oa-codex-integration", func(r *appConnection) { r.Checked, r.Connected, r.Running = true, true, true })
	}
	restart()
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateNeedsRestart {
		t.Fatalf("after a runtime restart: %+v", row)
	}
	run.d.connections.attached("oa-codex-integration", time.Now())
	restart()
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateConnected {
		t.Fatalf("after the helper attached and a restart: %+v", row)
	}
}

// A chat's helper attaches before anything checked the app's settings, and
// the record outlives a restart. The row reads as it does without a record:
// connected for an app with no settings of its own, connecting for an
// integration until its first check answers.
func TestAnAttachedChatIsNoAnsweredCheck(t *testing.T) {
	run := newRemovalRun(t)
	if out := run.register("oa-codex-integration", "Codex"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	run.d.connections.file = filepath.Join(t.TempDir(), appConnectionsFile)
	restart := func(r *removalRun) {
		file := r.d.connections.file
		r.d.connections = appConnections{}
		r.d.connections.open(file)
	}
	run.d.connections.attached("oa-codex-integration", time.Now())
	for _, when := range []string{"at once", "after a restart"} {
		if row := connectionRowOf(t, run); row.State != applications.ConnectionStateConnected {
			t.Fatalf("an app with no settings of its own, %s: %+v", when, row)
		}
		restart(run)
	}
	helper := `C:\Program Files\OpenAbstractions\integrations\oa-codex-integration\oa-codex-integration.exe`
	run, host, _ := connectAppRun(t, helper)
	run.d.connections.file = filepath.Join(t.TempDir(), appConnectionsFile)
	run.d.connections.attached("oa-codex-integration", time.Now())
	for _, when := range []string{"at once", "after a restart"} {
		if row := connectionRowOf(t, run); row.State != applications.ConnectionStateConnecting {
			t.Fatalf("an integration before its first check, %s: %+v", when, row)
		}
		restart(run)
	}
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateConnected {
		t.Fatalf("after the first check: %+v", row)
	}
}

// A repair the start check could not finish runs again at the next
// discovery pass of the same registration.
func TestAFailedRepairIsTriedAtTheNextCheck(t *testing.T) {
	run, host, stand := connectAppRun(t, `C:\Program Files\Codex\resources\mcp.exe`)
	host.integrationCalls = &stuckIntegration{stand}
	if !host.checkedOnce("oa-codex-integration", "r1") {
		t.Fatal("a new registration was not checked")
	}
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if !host.checkedOnce("oa-codex-integration", "r1") {
		t.Fatal("a failed repair waits for the next runtime start")
	}
	host.integrationCalls = stand
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); stand.updates != 1 || row.State != applications.ConnectionStateConnected {
		t.Fatalf("after the next check: %d updates, row %+v", stand.updates, row)
	}
	if host.checkedOnce("oa-codex-integration", "r1") {
		t.Fatal("a finished repair runs again")
	}
}

// A helper that answers it could not read its app's settings reads
// "Couldn't check" with no second sentence: the helper did answer. The
// repair's Activity line names the app and the way to keep it off.
func TestAnUnreadSettingsCheckSaysOnlyCouldntCheck(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	stand.unread = true
	if err := host.connectApp(t.Context(), run.d.owner, "oa-codex-integration", applications.ConnectedByInstall); err != nil {
		t.Fatal(err)
	}
	if row := connectionRowOf(t, run); row.Reason != "" {
		t.Fatalf("after Turn on an unread check reads %+v", row)
	}
	run, host, stand = connectAppRun(t, "")
	if err := host.connectApp(t.Context(), run.d.owner, "oa-codex-integration", applications.ConnectedByInstall); err != nil {
		t.Fatal(err)
	}
	stand.unread = true
	host.checkedOnce("oa-codex-integration", "r1")
	host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateCouldntCheck || row.Reason != "" {
		t.Fatalf("at the start check an unread check reads %+v", row)
	}
	if got, want := connectedAgainLine("Codex"), "Connected Codex again. Its settings no longer started OpenAbstractions. To keep it off, turn it off on the Apps page."; got != want {
		t.Fatalf("the repair's Activity line reads %q", got)
	}
}

// A Turn on whose agent enrollment did not apply answers that outcome and
// reason, never Applied.
func TestAFailedEnrollmentIsTurnOnsAnswer(t *testing.T) {
	for in, want := range map[applications.Outcome]applications.ConnectOutcome{
		applications.OutcomeConflict:    applications.ConnectOutcomeConflict,
		applications.OutcomeForbidden:   applications.ConnectOutcomeForbidden,
		applications.OutcomeInvalid:     applications.ConnectOutcomeInvalid,
		applications.OutcomeUnavailable: applications.ConnectOutcomeUnavailable,
	} {
		got := enrollmentConnectResult(applications.AgentEnrollmentResult{Outcome: in, Reason: "why"}, "r1")
		if got.Outcome != want || got.Reason != "why" {
			t.Errorf("%s: %+v", in, got)
		}
	}
}
