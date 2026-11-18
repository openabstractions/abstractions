package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"

	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logservice "github.com/openabstractions/abstraction-logging/go/service"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// logsRuntime serves an isolated runtime whose logging service keeps a
// tiered store and reads this platform's native sources, gated by the
// shipped rights catalogue, with this test program as the person's own log
// viewer, the Panel. It returns the store and an engine's emitter.
func logsRuntime(t *testing.T) (*logstore.FileSink, logstore.Emitter) {
	t.Helper()
	own(t)
	root := t.TempDir()
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{ApplicationLogs: true})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rights.LoadDecisionPolicyWithDefinitions(filepath.Join(root, "rights.json"), []string{host.LogHistoryAction}, catalog)
	if err != nil {
		t.Fatal(err)
	}
	sink, err := logstore.OpenTieredFileSink(filepath.Join(root, "logging", "records.jsonl"), logstore.ResolvedLogsRetention{}, logstore.TierPolicy{
		BatchInterval: 20 * time.Millisecond, Report: func(err error) { t.Errorf("store: %v", err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })
	panelConfigRuntimeWith(t, func(o *host.Options) {
		o.Sink = sink
		o.LogApplicationHistoryPolicy = host.ApplicationHistoryPolicyFromRights(policy)
		o.LogApplicationHistoryPolicy.Person = func(context.Context, *identity.Peer) error { return nil }
		o.LogSourcePolicy = host.SourcePolicyFromRights(policy)
	})
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	account, err := principal.Account()
	if err != nil {
		t.Fatal(err)
	}
	engine, err := logstore.PrepareApplicationResource(filepath.Join(root, "engine.exe"))
	if err != nil {
		t.Fatal(err)
	}
	return sink, logstore.Emitter{Version: 1, Account: account, Program: engine.Program, Key: engine.CapturedFileKey}
}

func readLogsView(t *testing.T, path string) logsView {
	t.Helper()
	h := newTestPanel(t).handler("test-key")
	r := panelRequest(t, h, path, nil)
	if r.Code != 200 {
		t.Fatalf("%s: %d %s", path, r.Code, r.Body.String())
	}
	var view logsView
	if err := json.Unmarshal(r.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Outcome != "page" {
		t.Fatalf("%s: outcome %s", path, view.Outcome)
	}
	return view
}

// The Logs page's data reads view@1 through the real runtime host: OA records
// and the platform's native log interleaved by time, newest first, a crash
// marked, the search text applied by the service, and following returns a
// record written after it began within a second.
func TestLogsViewInterleavesAndFollows(t *testing.T) {
	sink, engine := logsRuntime(t)
	nonce := make([]byte, 6)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(nonce)
	since := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	admit := func(level logstore.Level, msg string, attrs map[string]string) {
		t.Helper()
		if err := sink.AdmitAttributed(logstore.Record{Schema: 1, Time: logstore.At(time.Now()), Level: level, Msg: msg, Attrs: attrs}, engine); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	admit(logstore.LevelInfo, "first "+id, nil)
	native := reportNativeTestEvent(t, "OATestLogsPage"+id, "native "+id)
	time.Sleep(20 * time.Millisecond)
	admit(logstore.LevelWarn, "second "+id, nil)
	admit(logstore.Level(wire.CrashLevel), "crash", map[string]string{"crash.kind": "panic", "crash.value": "boom " + id})
	sink.Flush()

	query := url.Values{"since": {since}}
	var view logsView
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		view = readLogsView(t, "/logs/view?"+query.Encode())
		found := 0
		for _, row := range view.Rows {
			if strings.Contains(row.Message, id) || row.Crash != nil {
				found++
			}
		}
		want := 3
		if native {
			want = 4
		}
		if found >= want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("rows never arrived: %+v", view.Rows)
		}
	}
	index := map[string]int{}
	for i, row := range view.Rows {
		if i > 0 && row.Time > view.Rows[i-1].Time {
			t.Errorf("row %d (%s) is newer than row %d (%s)", i, row.Time, i-1, view.Rows[i-1].Time)
		}
		switch {
		case row.Crash != nil && strings.Contains(row.Crash.Value, id):
			index["crash"] = i
			if row.Crash.Kind != "panic" || row.Source != "oa" {
				t.Errorf("crash row %+v", row)
			}
		case strings.Contains(row.Message, "first "+id):
			index["first"] = i
		case strings.Contains(row.Message, "second "+id):
			index["second"] = i
			if row.Program == "" || row.Source != "oa" {
				t.Errorf("OA row %+v", row)
			}
		case strings.Contains(row.Message, "native "+id):
			index["native"] = i
			if row.Source != "windows/application" || row.SourceName != "Windows Application log" || row.Tier != "native" {
				t.Errorf("native row %+v", row)
			}
		}
	}
	if !(index["crash"] < index["second"] && index["second"] < index["first"]) {
		t.Fatalf("OA rows out of order: %v", index)
	}
	if native {
		if _, ok := index["native"]; !ok || !(index["second"] < index["native"] && index["native"] < index["first"]) {
			t.Fatalf("the native row is not interleaved by time: %v", index)
		}
	}
	if view.Follow == "" || len(view.Refused) != 0 {
		t.Fatalf("follow %q refused %v", view.Follow, view.Refused)
	}

	// The search text is the service's filter.
	searched := readLogsView(t, "/logs/view?"+url.Values{"since": {since}, "text": {"SECOND " + id}}.Encode())
	if len(searched.Rows) != 1 || !strings.Contains(searched.Rows[0].Message, "second "+id) {
		t.Fatalf("search: %+v", searched.Rows)
	}

	// Following returns a record written while it waits.
	written := make(chan time.Time, 1)
	go func() {
		time.Sleep(500 * time.Millisecond)
		at := time.Now()
		if err := sink.AdmitAttributed(logstore.Record{Schema: 1, Time: logstore.At(at), Level: logstore.LevelInfo, Msg: "followed " + id}, engine); err != nil {
			t.Error(err)
		}
		written <- at
	}()
	follow := url.Values{"since": {since}, "mode": {"follow"}, "cursor": {view.Follow}, "wait": {"10000"}}
	var followed logsView
	var at time.Time
	for deadline := time.Now().Add(15 * time.Second); ; {
		followed = readLogsView(t, "/logs/view?"+follow.Encode())
		if hasLogsRow(followed, "followed "+id) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("following never returned the new record: %+v", followed.Rows)
		}
		follow.Set("cursor", followed.Follow)
	}
	at = <-written
	// A push answers before the request's own wait ends; the bound is that
	// wait, shortened to the test's remaining deadline.
	bound := 10 * time.Second
	if end, ok := t.Deadline(); ok && time.Until(end) < bound {
		bound = time.Until(end)
	}
	if latency := time.Since(at); latency > bound {
		t.Errorf("following took %v, bound %v", latency, bound)
	}
	t.Logf("followed after %v", time.Since(at))

	// A source alone reads that source; an unknown one is refused by the Panel.
	h := newTestPanel(t).handler("test-key")
	if r := panelRequest(t, h, "/logs/view?source=none/source", nil); r.Code != 400 {
		t.Fatalf("unknown source: %d", r.Code)
	}
}

func hasLogsRow(view logsView, message string) bool {
	for _, row := range view.Rows {
		if row.Message == message {
			return true
		}
	}
	return false
}

// A program the Panel names and may not read, and a source that may have
// lost rows, read as one sentence.
func TestLogsNoticeIsOneSentence(t *testing.T) {
	// The program path is in this platform's spelling, as a log source names it.
	program := filepath.Join(string(filepath.Separator)+"Apps", "notes.exe")
	got := logsNotice([]string{program, "windows/security"}, []string{"windows/system"})
	if got != "No permission lets this Panel read notes, Windows Security log, and rows may be missing from Windows System log." {
		t.Fatalf("notice %q", got)
	}
	if logsNotice(nil, nil) != "" {
		t.Fatal("an empty notice")
	}
}

// The Logs page serves its filters on arrival and the source chooser holds
// All and this platform's system logs.
func TestLogsPageServesItsFilters(t *testing.T) {
	own(t)
	h := newTestPanel(t).handler("test-key")
	r := panelRequest(t, h, "/logs?k=test-key", nil)
	if r.Code != 200 {
		t.Fatalf("/logs: %d", r.Code)
	}
	body := r.Body.String()
	for _, want := range []string{`id="logs-source"`, `<option value="">All</option>`, `id="logs-text" type="search"`, `id="logs-package"`, `data-ready-owner="page"`} {
		if !strings.Contains(body, want) {
			t.Errorf("/logs lacks %s", want)
		}
	}
	for _, id := range nativeLogSources() {
		if !strings.Contains(body, `value="source:`+id+`"`) {
			t.Errorf("/logs lacks source %s", id)
		}
	}
	if r := panelRequest(t, h, "/logs/view?program=a&source=windows/system", nil); r.Code != 400 {
		t.Fatalf("program and source: %d", r.Code)
	}
}

func TestLogsPageReportsUnavailableWhenLogLockFails(t *testing.T) {
	own(t)
	path := filepath.Join(t.TempDir(), "records")
	if err := os.MkdirAll(filepath.Join(path+".history", "writer.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	sink, err := logstore.OpenTieredFileSink(path, logstore.ResolvedLogsRetention{}, logstore.TierPolicy{})
	if sink != nil || err == nil {
		t.Fatalf("logging opened without its writer lock: %v", err)
	}
	t.Run("supported view without a sink", func(t *testing.T) {
		panelConfigRuntimeWith(t, func(o *host.Options) {
			o.LogApplicationHistoryPolicy.Check = func(context.Context, *identity.Peer, logservice.ApplicationHistoryQuery) ([]bool, error) {
				t.Error("the unavailable logging view attempted a history check")
				return nil, nil
			}
		})
		h := newTestPanel(t).handler("test-key")
		response := panelRequest(t, h, "/logs/view?mode=read", nil)
		body := response.Body.String()
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(body, "OpenAbstractions logging is unavailable.") ||
			strings.Contains(body, "No records") {
			t.Fatalf("logs view failed to show unavailability: %d %q", response.Code, body)
		}
	})
	t.Run("incompatible logging view", func(t *testing.T) {
		panelConfigRuntime(t)
		h := newTestPanel(t).handler("test-key")
		response := panelRequest(t, h, "/logs/view?mode=read", nil)
		body := response.Body.String()
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(body, "service resolution: incompatible") {
			t.Fatalf("logs view lost the protocol incompatibility: %d %q", response.Code, body)
		}
	})
}

// TestServeLogsForScreenshots serves the Panel against an isolated runtime
// holding a few fixture records, for scripts/panel_screenshots.py
// --panel-url: an app's info and warning, an error with the records before
// it marked, a crash, and this computer's Event Log or journal rows of the
// last hour. It runs only when OA_PANEL_SHOT_DIR names a folder: it writes
// the Panel's URL to url.txt there and serves until a file named stop
// appears, or ten minutes pass.
func TestServeLogsForScreenshots(t *testing.T) {
	dir := os.Getenv("OA_PANEL_SHOT_DIR")
	if dir == "" {
		t.Skip("OA_PANEL_SHOT_DIR is not set")
	}
	sink, engine := logsRuntime(t)
	notes, err := logstore.PrepareApplicationResource(filepath.Join(t.TempDir(), "Notes.exe"))
	if err != nil {
		t.Fatal(err)
	}
	app := logstore.Emitter{Version: 1, Account: engine.Account, Program: notes.Program, Key: notes.CapturedFileKey}
	for _, r := range []struct {
		emitter logstore.Emitter
		level   logstore.Level
		msg     string
		attrs   map[string]string
	}{
		{app, logstore.LevelInfo, "Opened the library", map[string]string{"items": "214"}},
		{engine, logstore.LevelInfo, "Model loaded", nil},
		{app, logstore.LevelWarn, "Thumbnail cache is almost full", nil},
		{app, logstore.LevelInfo, "Syncing 3 notes", nil},
		{logstore.Emitter{}, 0, "Backup finished", nil},
		{app, logstore.LevelError, "Sync failed: the server closed the connection", map[string]string{"attempt": "2"}},
		{engine, logstore.Level(wire.CrashLevel), "crash", map[string]string{"crash.kind": "panic", "crash.value": "index out of range"}},
	} {
		if r.emitter.Program == "" {
			// One row in this computer's own log, between the app's records.
			reportNativeTestEvent(t, "OATestLogsPage", r.msg)
			time.Sleep(time.Second)
			continue
		}
		if err := sink.AdmitAttributed(logstore.Record{Schema: 1, Time: logstore.At(time.Now()), Level: r.level, Msg: r.msg, Attrs: r.attrs}, r.emitter); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	sink.Flush()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: newTestPanel(t).handler("shot-key")}
	go server.Serve(listener)
	defer server.Close()
	if err := os.WriteFile(filepath.Join(dir, "url.txt"), []byte("http://"+listener.Addr().String()+"/?k=shot-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "stop")); err == nil {
			return
		}
	}
}
