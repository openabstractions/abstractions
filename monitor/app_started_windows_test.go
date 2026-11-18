//go:build windows

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"golang.org/x/sys/windows"
)

// filetimeOf is pid's creation time as a FILETIME count.
func filetimeOf(t *testing.T, pid int) string {
	t.Helper()
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		t.Fatal(err)
	}
	return strconv.FormatUint(uint64(creation.HighDateTime)<<32|uint64(creation.LowDateTime), 10)
}

// comfyStopSchema is ComfyUI's backend.stop input_schema
// (adopters/comfyui/node/oa_native_host.py).
const comfyStopSchema = `{"type":"object","properties":{"reason":{"type":"string","enum":["task_done","next_job"]}},"required":["reason"],"additionalProperties":false}`

// appStopGateway stands in for the runtime's applications@3 gateway behind
// the real generated dispatcher and client. Its application holds one owned
// instance, serves backend.stop, answers every call applied and ends no
// process.
type appStopGateway struct {
	applications.Applications
	name     string
	declared bool // the kept manifest restricts backend.stop to the starter
	mu       sync.Mutex
	calls    []appStopGatewayCall
}

type appStopGatewayCall struct {
	key  string
	call appmodel.GatewayCall
}

func (g *appStopGateway) Observe(q applications.Query) (applications.Page, error) {
	manifest := registrationwire.Manifest{Version: "applications@3", Name: g.name, Title: "ComfyUI",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1", Commands: []appmodel.DeclaredCommand{{Name: "backend.stop", Class: appmodel.CommandClassCommit}}}}
	if g.declared {
		manifest.Requests = []registrationwire.RequestedPermission{{Action: "abstraction.facade/command.commit",
			Resource: `{"command":"backend.stop","caller":"starter"}`, Purpose: "Only the agent that started this ComfyUI may stop it. You can stop it from the Panel."}}
	}
	if q.Application != g.name {
		return applications.Page{Outcome: applications.OutcomePage}, nil
	}
	row := nativeRegistrationFixture(manifest, `C:\OA\comfyui-connector.exe`, "r1", strings.Repeat("a", 64), []string{"live"})
	return applications.Page{Outcome: applications.OutcomePage, Registrations: []registrationwire.Registration{row}}, nil
}

func (g *appStopGateway) Commands(q appmodel.CommandsQuery) (applications.CommandsResult, error) {
	return applications.CommandsResult{Outcome: applications.OutcomePage, Answer: &appmodel.CommandListing{Outcome: appmodel.ReadingOutcomePage,
		Application: q.Application, Instance: q.Instance, Commands: []appmodel.CommandSpec{{Name: "backend.stop", Title: "Stop", Class: appmodel.CommandClassCommit,
			InputSchema: comfyStopSchema, OutputSchema: `{"type":"object"}`, Targets: []string{}}}}}, nil
}

func (g *appStopGateway) Call(key string, call appmodel.GatewayCall) (applications.CallResult, error) {
	g.mu.Lock()
	g.calls = append(g.calls, appStopGatewayCall{key, call})
	g.mu.Unlock()
	return applications.CallResult{Outcome: applications.OutcomeApplied, Answer: &appmodel.Envelope{Result: &appmodel.CommandResult{Outcome: appmodel.CommandOutcomeApplied, IdempotencyKey: "inner", Effects: `{"status":"stop_requested"}`}}}, nil
}

func (g *appStopGateway) made() []appStopGatewayCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]appStopGatewayCall(nil), g.calls...)
}

// useAppStopGateway routes the Panel's applications@3 calls to g.
func useAppStopGateway(t *testing.T, g *appStopGateway) {
	previous := appStopTransport
	appStopTransport = func(context.Context) (applications.ApplicationsTransport, error) {
		return &applications.ApplicationsDispatcher{Handler: g}, nil
	}
	t.Cleanup(func() { appStopTransport = previous })
}

// startPing starts a process that runs for two minutes, standing in for a
// started server, and returns it with its creation time.
func startPing(t *testing.T) (*exec.Cmd, string) {
	server := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"), "-n", "120", "127.0.0.1")
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Process.Kill(); _, _ = server.Process.Wait() })
	return server, filetimeOf(t, server.Process.Pid)
}

// The Apps page's line and Stop for a server OpenAbstractions started for an
// app (rulings 2026-11-12 points 3 and 5, and 2026-11-26 person call marker
// point 2): the line shows while the recorded process runs with its recorded
// creation time; Stop calls the app's starter-only backend.stop through the
// gateway as the Panel, then stops the process by PID after the grace when
// the application did not end it, and removes the record. A record whose
// process has ended is repaired away.
func TestTheAppsPageStopsAServerOpenAbstractionsStarted(t *testing.T) {
	folder := t.TempDir()
	previousFolder, previousGrace := appStartedFolder, appStopGrace
	appStartedFolder, appStopGrace = func() (string, error) { return folder, nil }, 500*time.Millisecond
	t.Cleanup(func() { appStartedFolder, appStopGrace = previousFolder, previousGrace })

	server, created := startPing(t)
	record := func(name string, processes ...appStartedProcess) {
		raw, _ := json.Marshal(appStartedRecord{V: 1, Application: name, Title: "ComfyUI", StartedUnixMs: time.Now().UnixMilli(), Port: 8188, Processes: processes})
		if err := os.WriteFile(filepath.Join(folder, name+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// A reused PID with another creation time is no server of OA's.
	record("comfyui", appStartedProcess{PID: server.Process.Pid, Created: "1"})
	if _, _, ok := readAppStarted("comfyui"); ok {
		t.Fatal("a reused PID counts as the started server")
	}
	if _, err := os.Stat(filepath.Join(folder, "comfyui.json")); !os.IsNotExist(err) {
		t.Fatal("the stale record was not repaired away")
	}

	launcher := appStartedProcess{PID: server.Process.Pid, Created: created}
	record("comfyui", launcher)
	path := filepath.Join(folder, "comfyui.json")
	previous := appStartedRecord{Application: "comfyui", Processes: []appStartedProcess{launcher}}
	next := appStartedRecord{Application: "comfyui", Title: "ComfyUI", Port: 8188,
		Processes: []appStartedProcess{launcher, {PID: 42, Created: "1"}}}
	if err := supervision.UpdateStartRecord(path, previous, next); err != nil {
		t.Fatal(err)
	}
	// The old timer expires after the replacement listener was recorded.
	appStopGrace = 0
	appFinishStop(t.Context(), folder, "comfyui", previous)
	appStopGrace = 500 * time.Millisecond
	if !appProcessRuns(launcher) {
		t.Fatal("the old stop killed the successor's shared launcher")
	}
	got, _, ok := readAppStarted("comfyui")
	if !ok {
		t.Fatal("the started server is not shown")
	}
	// The runtime's own log names who opened the host that started it: this
	// test process is the server's parent, standing in for the connector.
	host, hostCreated := strconv.Itoa(os.Getpid()), filetimeOf(t, os.Getpid())
	const opencode = `C:\Users\person\AppData\Local\opencode\opencode.exe`
	line := func(application, pid, created, opener string) logwire.Record {
		return logwire.Record{Time: "2026-11-12T20:00:00Z", Msg: "Started an app for the program that opened it",
			Attrs: map[string]string{"oa_event": "applications.owned.start", "application": application, "opener": opener, "host_pid": pid, "host_created": created}}
	}
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{
		line("comfyui", host, hostCreated, opencode),
		line("comfyui", host, "99999999999999999999", `C:\later\host.exe`),
		line("comfyui", "1", hostCreated, `C:\other\host.exe`),
		line("other", host, hostCreated, `C:\other\app.exe`),
	}}}
	previousHistory := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = previousHistory })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	if opener := appStartedOpener(context.Background(), "comfyui", got); opener != opencode {
		t.Fatalf("the join named %q", opener)
	}
	if appStartedLine("ComfyUI", got, "OpenCode") != "ComfyUI is running (started by OpenAbstractions for OpenCode)" ||
		appStartedLine("ComfyUI", got, "") != "ComfyUI is running (started by OpenAbstractions)" {
		t.Fatal("started line")
	}

	gateway := &appStopGateway{name: "comfyui", declared: true}
	useAppStopGateway(t, gateway)
	p := newTestPanel(t)
	mux := http.NewServeMux()
	p.appPageRoutes(mux, "test-key")
	w := panelRequest(t, mux, "/app/comfyui/stop", appActionBody{Confirm: true, StartOccurrence: got.Occurrence()})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "ComfyUI stops once its current prompt ends.") {
		t.Fatalf("stop: %d %s", w.Code, w.Body)
	}
	calls := gateway.made()
	if len(calls) != 1 || calls[0].key == "" || calls[0].call.Application != "comfyui" || calls[0].call.Instance != "live" ||
		calls[0].call.Tool != "backend.stop" || calls[0].call.Arguments != `{"reason":"task_done"}` || calls[0].call.IdempotencyKey != "" {
		t.Fatalf("the Panel's stop reached the gateway as %+v", calls)
	}
	if _, err := os.Stat(filepath.Join(folder, "comfyui.stop")); !os.IsNotExist(err) {
		t.Fatal("the Panel wrote a stop file")
	}
	// The stand-in application ends nothing: the backstop stops the server.
	exited := make(chan struct{})
	go func() { _, _ = server.Process.Wait(); close(exited) }()
	select {
	case <-exited:
	case <-time.After(30 * time.Second):
		t.Fatal("the server outlived Stop's grace")
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(folder, "comfyui.json")); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the record outlived the stopped server")
		}
	}
	if w := panelRequest(t, mux, "/app/comfyui/stop", appActionBody{Confirm: true}); !strings.Contains(w.Body.String(), "It has already stopped.") {
		t.Fatalf("second stop: %s", w.Body)
	}
	if len(gateway.made()) != 1 {
		t.Fatal("a stopped server was asked to stop again")
	}
}

// An app whose kept manifest declares no starter-only stop has no Stop: the
// facts say so, and a Stop sent anyway calls nothing and stops nothing.
func TestAnAppWithoutAStarterStopHasNoStop(t *testing.T) {
	_, p := appPagePanel(t, true)
	folder := t.TempDir()
	previousFolder, previousGrace := appStartedFolder, appStopGrace
	appStartedFolder, appStopGrace = func() (string, error) { return folder, nil }, 100*time.Millisecond
	t.Cleanup(func() { appStartedFolder, appStopGrace = previousFolder, previousGrace })
	server, created := startPing(t)
	started := appStartedRecord{V: 1, Application: "example", Title: "Example", StartedUnixMs: time.Now().UnixMilli(),
		Processes: []appStartedProcess{{PID: server.Process.Pid, Created: created}}}
	if err := supervision.PublishStartRecord(filepath.Join(folder, "example.json"), started, appProcessRuns); err != nil {
		t.Fatal(err)
	}
	gateway := &appStopGateway{name: "example"}
	useAppStopGateway(t, gateway)
	facts := func() *appStarted {
		rec := appPageRead(t, p, "/app/example/facts")
		var f appFacts
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &f) != nil || f.Started == nil {
			t.Fatalf("facts: %d %s", rec.Code, rec.Body)
		}
		return f.Started
	}
	if facts().Stop {
		t.Fatal("an app that declares no starter-only stop offers Stop")
	}
	body, _ := json.Marshal(appActionBody{Confirm: true, StartOccurrence: started.Occurrence()})
	if rec := appPagePost(t, p, "/app/example/stop", string(body)); !strings.Contains(rec.Body.String(), `"outcome":"refused"`) ||
		!strings.Contains(rec.Body.String(), "Example cannot be stopped from the Panel.") {
		t.Fatalf("stop without a declared stop: %s", rec.Body)
	}
	time.Sleep(4 * appStopGrace)
	if len(gateway.made()) != 0 || !appProcessRuns(started.Processes[0]) {
		t.Fatal("a Stop the app does not offer called the gateway or stopped the server")
	}
	gateway.declared = true
	if !facts().Stop {
		t.Fatal("the declared starter-only stop is not offered")
	}
}

// The Panel fills only what a stop's input_schema requires, with the first
// value it allows; a required value it cannot choose refuses the call.
func TestAppStopArgumentsFillOnlyChosenRequiredValues(t *testing.T) {
	for schema, want := range map[string]string{
		comfyStopSchema: `{"reason":"task_done"}`,
		`{"type":"object","properties":{"note":{"type":"string"}},"additionalProperties":false}`: `{}`,
		`{"type":"object","properties":{"why":{"const":"person"}},"required":["why"]}`:           `{"why":"person"}`,
		`{"type":"object","properties":{"note":{"type":"string"}},"required":["note"]}`:          "",
		`{"type":"object","properties":{"n":{"type":"integer","enum":["x"]}},"required":["n"]}`:  "",
	} {
		got, ok := appStopArguments(schema)
		if ok != (want != "") || got != want {
			t.Errorf("%s: %q %v", schema, got, ok)
		}
	}
}

func TestStaleAppStopAndPruneLeaveTheSuccessorOccurrence(t *testing.T) {
	folder := t.TempDir()
	oldFolder := appStartedFolder
	appStartedFolder = func() (string, error) { return folder, nil }
	t.Cleanup(func() { appStartedFolder = oldFolder })
	gateway := &appStopGateway{name: "comfyui", declared: true}
	useAppStopGateway(t, gateway)
	path, stop := filepath.Join(folder, "comfyui.json"), filepath.Join(folder, "comfyui.stop")
	old := appStartedProcess{PID: os.Getpid(), Created: "1"}
	current := appStartedProcess{PID: os.Getpid(), Created: filetimeOf(t, os.Getpid())}
	oldRecord := appStartedRecord{Application: "comfyui", Processes: []appStartedProcess{old}}
	newRecord := appStartedRecord{Application: "comfyui", Processes: []appStartedProcess{current}}
	for _, record := range []appStartedRecord{oldRecord, newRecord} {
		if err := supervision.PublishStartRecord(path, record, appProcessRuns); err != nil {
			t.Fatal(err)
		}
	}
	// A stop request an earlier version left beside the record.
	if err := os.WriteFile(stop, []byte(`{"v":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newTestPanel(t)
	mux := http.NewServeMux()
	p.appPageRoutes(mux, "test-key")
	w := panelRequest(t, mux, "/app/comfyui/stop", appActionBody{Confirm: true, StartOccurrence: oldRecord.Occurrence()})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"outcome":"stale"`) {
		t.Fatalf("stale stop: %d %s", w.Code, w.Body)
	}
	if len(gateway.made()) != 0 {
		t.Fatal("a stale Stop called the gateway")
	}
	appFinishStop(t.Context(), folder, "comfyui", oldRecord)
	if got, ok := supervision.ReadStartRecord(path, "comfyui"); !ok || got.Processes[0] != current {
		t.Fatalf("successor record was cleared: %+v", got)
	}
	if _, err := os.Stat(stop); err != nil {
		t.Fatal("the old occurrence's prune touched the successor's folder")
	}
}
