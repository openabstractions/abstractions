package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	operators "github.com/openabstractions/abstraction-download/go/abstraction/download/operators"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
)

// fakeDownloads answers as the runtime's download and job operators do. older
// makes ListDownloads, Pause, Resume and Raise answer unknown_method, as a
// runtime from before the download operator does.
type fakeDownloads struct {
	older bool
	// noDetails makes ReadDownloadDetails alone answer unknown_method, as a
	// runtime from before the details read does.
	noDetails bool
	details   map[string]operators.DownloadDetails
	page      operators.DownloadPage
	units     api.WorkUnitPage
	intent    api.OperatorIntentOutcome
	cancel    api.OperatorCancellationOutcome
	called    []string
	cursors   []string
}

func (f *fakeDownloads) unknown() error {
	return &operators.ServiceError{Code: operators.ServiceErrorCodeUnknownMethod, Message: "unknown method"}
}

func (f *fakeDownloads) ListDownloads(_ context.Context, cursor string, limit int64) (operators.DownloadPage, error) {
	f.called, f.cursors = append(f.called, "list"), append(f.cursors, cursor)
	if limit != 32 {
		return operators.DownloadPage{}, &operators.ServiceError{Code: operators.ServiceErrorCodeHandlerError}
	}
	if f.older {
		return operators.DownloadPage{}, f.unknown()
	}
	return f.page, nil
}

func (f *fakeDownloads) intentFor(name, id string) (api.OperatorIntent, error) {
	f.called = append(f.called, name+" "+id)
	if f.older {
		return api.OperatorIntent{}, &api.ServiceError{Code: api.ServiceErrorCodeUnknownMethod}
	}
	return api.OperatorIntent{Outcome: f.intent}, nil
}

func (f *fakeDownloads) RaiseOperation(_ context.Context, id string) (api.OperatorIntent, error) {
	return f.intentFor("raise", id)
}
func (f *fakeDownloads) PauseOperation(_ context.Context, id string) (api.OperatorIntent, error) {
	return f.intentFor("pause", id)
}
func (f *fakeDownloads) ResumeOperation(_ context.Context, id string) (api.OperatorIntent, error) {
	return f.intentFor("resume", id)
}
func (f *fakeDownloads) CancelOperation(_ context.Context, id string) (api.OperatorCancellation, error) {
	f.called = append(f.called, "cancel "+id)
	return api.OperatorCancellation{Outcome: f.cancel}, nil
}
func (f *fakeDownloads) ReadDownloadDetails(_ context.Context, heads []string) (operators.DownloadDetailsPage, error) {
	f.called = append(f.called, "details")
	if f.older || f.noDetails {
		return operators.DownloadDetailsPage{}, f.unknown()
	}
	page := operators.DownloadDetailsPage{Outcome: api.InventoryOutcomePage, Details: []operators.DownloadDetails{}}
	for _, head := range heads {
		if d, ok := f.details[head]; ok {
			page.Details = append(page.Details, d)
		}
	}
	return page, nil
}
func (f *fakeDownloads) RestartOperation(_ context.Context, id string) (operators.RestartResult, error) {
	f.called = append(f.called, "restart "+id)
	return operators.RestartResult{Outcome: operators.RestartOutcomeRestarted, Operation: "op-9", KeptBytes: 21 << 30}, nil
}
func (f *fakeDownloads) DeletePartial(_ context.Context, id string) (operators.DeletePartialResult, error) {
	f.called = append(f.called, "delete "+id)
	return operators.DeletePartialResult{Outcome: operators.DeletePartialOutcomeDeleted, Freed: 21 << 30}, nil
}
func (f *fakeDownloads) ListAccountUnits(_ context.Context, cursor string) (api.WorkUnitPage, error) {
	f.called, f.cursors = append(f.called, "units"), append(f.cursors, cursor)
	return f.units, nil
}

// downloadRows is a page with a moving download, a waiting one, a paused
// group and a failed one, as the download operator lists them.
func downloadRows() operators.DownloadPage {
	return operators.DownloadPage{Outcome: api.InventoryOutcomePage, Next: "c2", Rows: []operators.DownloadRow{
		{Head: "op-1", ApplicationTitle: "ComfyUI", State: api.WorkStateRunning, Progress: api.WorkProgress{Done: 3 << 30, Total: 6 << 30}, Operations: 1, Complete: true,
			ScheduleClass: "interactive", BytesPerSecond: 12 << 20, SecondsLeft: 256, Label: "Flux model"},
		{Head: "op-2", ApplicationTitle: "OpenAbstractions", State: api.WorkStatePending, Operations: 1, Complete: true, ScheduleClass: "background", Waiting: "pool:ahead:2", Reason: "2 downloads ahead", Label: "Engine"},
		{Head: "op-3", Group: true, ApplicationTitle: "Setup", State: api.WorkStateRunning, Operations: 4, Complete: true, ScheduleClass: "normal", Paused: true, Waiting: "intent:paused", Reason: "Paused", Label: "Z-Image-Turbo"},
		{Head: "op-4", ApplicationTitle: "Ollama", State: api.WorkStateFailed, Operations: 1, Complete: true, ScheduleClass: "normal", Label: "Llama",
			Failure: &api.WorkFailure{Classification: api.FailureClassPermanent, Message: "Refused: address is on your local network", Cause: api.FailureCauseRefused}, Refusal: "local_network"},
	}}
}

func downloadsRequest(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "127.0.0.1:8734"
	r.Header.Set("X-Panel-Key", "test-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Each row carries the details ReadDownloadDetails reads for it; a runtime
// that answers unknown_method for that read leaves the rows without them.
func TestDownloadsRowsCarryTheirDetails(t *testing.T) {
	own(t)
	for _, older := range []bool{false, true} {
		fake := &fakeDownloads{page: downloadRows(), noDetails: older, details: map[string]operators.DownloadDetails{
			"op-4": {Head: "op-4", UpdatedAt: "2026-12-30T10:00:00.000000Z", PartialBytes: 5 << 20, Source: "internet"}}}
		h := (&servicePanel{downloads: fake}).handler("test-key")
		r := downloadsRequest(t, h, "GET", "/downloads/rows", "")
		var view struct{ Rows []map[string]any }
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &view) != nil || len(view.Rows) != 4 {
			t.Fatalf("listing (details read unknown: %v): %d %s", older, r.Code, r.Body.String())
		}
		failed := view.Rows[3]
		want := map[string]any{"PartialBytes": float64(5 << 20), "Source": "internet", "UpdatedAt": "2026-12-30T10:00:00.000000Z", "Refusal": "local_network"}
		if older {
			want = map[string]any{"PartialBytes": float64(0), "Source": "", "UpdatedAt": "", "Refusal": "local_network"}
		}
		for k, v := range want {
			if failed[k] != v {
				t.Fatalf("details read unknown: %v; the failed row's %s is %v: %v", older, k, failed[k], failed)
			}
		}
	}
}

func TestDownloadsListsTheOperatorsRows(t *testing.T) {
	own(t)
	fake := &fakeDownloads{page: downloadRows()}
	h := (&servicePanel{downloads: fake}).handler("test-key")
	r := downloadsRequest(t, h, "GET", "/downloads/rows?cursor=c1", "")
	var view struct {
		Outcome  string
		Rows     []map[string]any
		Next     string
		Complete bool
		Activity bool
	}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &view) != nil {
		t.Fatalf("listing: %d %s", r.Code, r.Body.String())
	}
	if view.Outcome != "page" || len(view.Rows) != 4 || view.Next != "c2" || view.Activity || fake.cursors[0] != "c1" {
		t.Fatalf("the page %s", r.Body.String())
	}
	first, failed := view.Rows[0], view.Rows[3]
	if first["ApplicationTitle"] != "ComfyUI" || first["State"] != "running" || first["ScheduleClass"] != "interactive" || first["BytesPerSecond"] != float64(12<<20) || first["SecondsLeft"] != float64(256) {
		t.Fatalf("the moving row %v", first)
	}
	if failed["Refusal"] != "local_network" || failed["Failure"].(map[string]any)["Message"] == "" {
		t.Fatalf("the failed row %v", failed)
	}
	if view.Rows[1]["Reason"] != "2 downloads ahead" {
		t.Fatalf("the waiting row carries no reason: %v", view.Rows[1])
	}
	if first["PartialBytes"] != float64(0) || first["Source"] != "" {
		t.Fatalf("a row without details carries some: %v", first)
	}
	// The page itself renders at /downloads, in the main navigation.
	page := downloadsRequest(t, h, "GET", "/downloads?k=test-key", "")
	if page.Code != 200 || !strings.Contains(page.Body.String(), "Files your apps and OpenAbstractions download.") || !strings.Contains(page.Body.String(), `class="oa-nav-item active" href="/downloads?k=`) {
		t.Fatalf("the page: %d", page.Code)
	}
	if item, ok := navItemByID("downloads"); !ok || item.Group != "main" || item.Path != "/downloads" {
		t.Fatalf("the navigation item %+v", item)
	}
}

func TestDownloadsButtonsReachTheirOperators(t *testing.T) {
	own(t)
	fake := &fakeDownloads{intent: api.OperatorIntentOutcomeRequested, cancel: api.OperatorCancellationOutcomeRequested}
	h := (&servicePanel{downloads: fake}).handler("test-key")
	for _, action := range []string{"pause", "resume", "raise", "cancel"} {
		r := downloadsRequest(t, h, "POST", "/downloads/rows", `{"operation":"op-3","action":"`+action+`"}`)
		if r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"Outcome":"requested"}` {
			t.Fatalf("%s: %d %s", action, r.Code, r.Body.String())
		}
	}
	if got := strings.Join(fake.called, ","); got != "pause op-3,resume op-3,raise op-3,cancel op-3" {
		t.Fatalf("the operators were called %s", got)
	}
	// Each OperatorIntentOutcome reaches the page as its word.
	for _, outcome := range api.OperatorIntentOutcomeValues() {
		fake.intent = outcome
		r := downloadsRequest(t, h, "POST", "/downloads/rows", `{"operation":"op-1","action":"pause"}`)
		if r.Code != 200 || !strings.Contains(r.Body.String(), `"`+outcome.String()+`"`) {
			t.Fatalf("%s: %d %s", outcome, r.Code, r.Body.String())
		}
	}
}

func TestDownloadsFallBackToActivityOnAnOlderRuntime(t *testing.T) {
	own(t)
	fake := &fakeDownloads{older: true, units: api.WorkUnitPage{Outcome: api.InventoryOutcomePage, Complete: true, Units: []api.WorkUnit{
		{Head: "op-9", Group: true, State: api.WorkStateRunning, Progress: api.WorkProgress{Done: 1, Total: 4}, Operations: 4, Complete: true, Label: "Z-Image-Turbo", Waiting: "network:metered"},
	}}}
	h := (&servicePanel{downloads: fake}).handler("test-key")
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	downloadsFallbackLogged.Store(false)
	for range 2 {
		r := downloadsRequest(t, h, "GET", "/downloads/rows", "")
		var view struct {
			Outcome  string
			Rows     []map[string]any
			Activity bool
		}
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &view) != nil || !view.Activity || view.Outcome != "page" || len(view.Rows) != 1 {
			t.Fatalf("fallback: %d %s", r.Code, r.Body.String())
		}
		row := view.Rows[0]
		if row["Head"] != "op-9" || row["Group"] != true || row["Operations"] != float64(4) || row["ApplicationTitle"] != "" || row["Reason"] != "" || row["BytesPerSecond"] != float64(0) {
			t.Fatalf("an older runtime's unit %v", row)
		}
	}
	if n := strings.Count(logged.String(), "Downloads shows Activity's units of work"); n != 1 {
		t.Fatalf("%d log lines: %q", n, logged.String())
	}
	// Pause on an older runtime answers unsupported; Cancel still reaches
	// the job operator.
	r := downloadsRequest(t, h, "POST", "/downloads/rows", `{"operation":"op-9","action":"pause"}`)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"unsupported"`) {
		t.Fatalf("pause on an older runtime: %d %s", r.Code, r.Body.String())
	}
	fake.cancel = api.OperatorCancellationOutcomeAlreadyTerminal
	r = downloadsRequest(t, h, "POST", "/downloads/rows", `{"operation":"op-9","action":"cancel"}`)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"already_terminal"`) {
		t.Fatalf("cancel on an older runtime: %d %s", r.Code, r.Body.String())
	}
}

func TestDownloadsRefuseMalformedInput(t *testing.T) {
	own(t)
	fake := &fakeDownloads{intent: api.OperatorIntentOutcomeRequested}
	h := (&servicePanel{downloads: fake}).handler("test-key")
	long := strings.Repeat("a", 129)
	for name, c := range map[string]struct{ method, path, body string }{
		"long cursor":    {"GET", "/downloads/rows?cursor=" + long, ""},
		"no operation":   {"POST", "/downloads/rows", `{"action":"pause"}`},
		"long operation": {"POST", "/downloads/rows", `{"operation":"` + long + `","action":"pause"}`},
		"unknown action": {"POST", "/downloads/rows", `{"operation":"op-1","action":"erase"}`},
		"no action":      {"POST", "/downloads/rows", `{"operation":"op-1"}`},
		"unknown field":  {"POST", "/downloads/rows", `{"operation":"op-1","action":"pause","app":"x"}`},
		"two actions":    {"POST", "/downloads/rows", `{"operation":"op-1","action":"pause"}{"operation":"op-2","action":"pause"}`},
		"oversized body": {"POST", "/downloads/rows", `{"operation":"op-1","action":"pause","pad":"` + strings.Repeat("x", 5000) + `"}`},
		"not json":       {"POST", "/downloads/rows", `pause`},
		"wrong method":   {"PUT", "/downloads/rows", `{}`},
	} {
		r := downloadsRequest(t, h, c.method, c.path, c.body)
		if r.Code != 400 && r.Code != 405 {
			t.Errorf("%s: %d %s", name, r.Code, r.Body.String())
		}
	}
	if len(fake.called) != 0 {
		t.Fatalf("a refused request reached the runtime: %v", fake.called)
	}
	// The route needs the Panel key.
	r := httptest.NewRequest("GET", "/downloads/rows", nil)
	r.Host = "127.0.0.1:8734"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code == 200 {
		t.Fatalf("an unkeyed read answered %s", w.Body.String())
	}
}

// noKindOperator and operatorHidden sit beside heldDownloads in
// olderDownloads at the depth of HTTPExecution's KindOperatorContract and
// KindOperatorService, so olderDownloads carries neither: Go leaves an
// ambiguous promoted method out of the method set. The runtime then serves no
// abstraction.download/operator@1, as one from before DL-O1.
type noKindOperator struct{}

func (noKindOperator) KindOperatorContract() string { return "" }
func (noKindOperator) KindOperatorService(*acceptanceprovider.KindView) api.ServedService {
	return nil
}

type operatorHidden struct{ noKindOperator }

type olderDownloads struct {
	heldDownloads
	operatorHidden
}

// TestDownloadsOnTheRuntimeWithoutTheDownloadOperator runs the production
// path against a real runtime that serves no abstraction.download/operator@1:
// the page lists the Setup install as one unit of Activity's, and Cancel
// reaches the job operator.
func TestDownloadsOnTheRuntimeWithoutTheDownloadOperator(t *testing.T) {
	own(t)
	if _, serves := any(olderDownloads{}).(acceptanceprovider.KindOperatorServer); serves {
		t.Fatal("the older runtime's executor still serves the download operator")
	}
	unitsRuntimeWith(t, olderDownloads{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ids := submitSetupInstall(t, ctx, "Z-Image-Turbo")
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	downloadsFallbackLogged.Store(false)
	h := (&servicePanel{}).handler("test-key")
	r := downloadsRequest(t, h, "GET", "/downloads/rows", "")
	var view struct {
		Outcome  string
		Rows     []map[string]any
		Activity bool
	}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &view) != nil || !view.Activity || view.Outcome != "page" || len(view.Rows) != 1 {
		t.Fatalf("listing: %d %s", r.Code, r.Body.String())
	}
	if row := view.Rows[0]; row["Head"] != ids[0] || row["Operations"] != float64(4) || row["Label"] != "Z-Image-Turbo" {
		t.Fatalf("the install's row %v", row)
	}
	if n := strings.Count(logged.String(), "Downloads shows Activity's units of work"); n != 1 {
		t.Fatalf("%d log lines: %q", n, logged.String())
	}
	r = downloadsRequest(t, h, "POST", "/downloads/rows", `{"operation":"`+ids[0]+`","action":"cancel"}`)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"requested"`) {
		t.Fatalf("cancel: %d %s", r.Code, r.Body.String())
	}
	for _, action := range []string{"pause", "resume", "raise"} {
		r = downloadsRequest(t, h, "POST", "/downloads/rows", `{"operation":"`+ids[0]+`","action":"`+action+`"}`)
		if r.Code != 200 || !strings.Contains(r.Body.String(), `"Outcome"`) {
			t.Fatalf("%s: %d %s", action, r.Code, r.Body.String())
		}
		t.Logf("%s answered %s", action, strings.TrimSpace(r.Body.String()))
	}
}

// Try again and Delete partial file reach the download operator with the
// row's head and answer its outcome and figures.
func TestDownloadsTryAgainAndDeletePartial(t *testing.T) {
	own(t)
	fake := &fakeDownloads{page: downloadRows()}
	h := (&servicePanel{downloads: fake}).handler("test-key")
	r := downloadsRequest(t, h, "POST", "/downloads/rows", `{"operation":"op-4","action":"restart"}`)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"Outcome":"restarted"`) || !strings.Contains(r.Body.String(), `"Operation":"op-9"`) {
		t.Fatalf("restart: %d %s", r.Code, r.Body)
	}
	r = downloadsRequest(t, h, "POST", "/downloads/rows", `{"operation":"op-4","action":"delete"}`)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"Outcome":"deleted"`) {
		t.Fatalf("delete: %d %s", r.Code, r.Body)
	}
	if got := strings.Join(fake.called, ","); got != "restart op-4,delete op-4" {
		t.Fatalf("calls: %s", got)
	}
}
