package main

import (
	"context"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

func TestActivityFoldsUnsignedRebuildsByPathAndDay(t *testing.T) {
	const program = `C:\Tools\maker.exe`
	day := time.Date(2026, 12, 12, 10, 0, 0, 0, time.Local)
	record := func(app, path string, at time.Time) logwire.Record {
		return logwire.Record{Time: at.Format(time.RFC3339Nano), Attrs: map[string]string{
			"oa_event": repinActivityEvent, "app": app, "program": path,
		}}
	}
	latest := day.Add(time.Minute)
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{
		record("maker", program, latest),
		record("maker", `C:\Other\maker.exe`, day),
		record("maker", program, day),
		record("maker", program, day.AddDate(0, 0, -1)),
	}}}
	old := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = old })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	response := panelRequest(t, (&servicePanel{}).handler("test-key"), "/activity/elevated", nil)
	page := decodePanel[activityPage](t, response.Code, response.Body.Bytes())
	if len(page.Events) != 3 || page.Events[0].At != latest.UnixMilli() || page.Events[0].Result != "2 updates at the same path" {
		t.Fatal(page)
	}
	if sections := runtimeRecordSections(history.page.Records[0]); len(sections) != 1 || sections[0] != "elevated" {
		t.Fatal(sections)
	}
}

// The administrator lines (rights RIGHTS-R27): only the runtime's session
// record becomes a row, worded "<App> ran as administrator; OpenAbstractions
// didn't ask"; the per-action log lines and other records stay out.
func TestActivityElevatedOneRowPerSessionRecord(t *testing.T) {
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{
		{Time: "2026-11-11T09:00:00Z", Msg: "Ran as administrator; OpenAbstractions didn't ask", Attrs: map[string]string{"oa_event": "rights.elevated.session", "program": `C:\Program Files\Tool\tool.exe`}},
		{Time: "2026-11-11T09:00:00Z", Msg: "Admitted an administrator's request without asking", Attrs: map[string]string{"oa_event": "rights.elevated.admit", "program": `C:\Program Files\Tool\tool.exe`, "action": "a.b/c", "resource": "r"}},
		{Time: "2026-11-11T09:00:01Z", Msg: "Application message", Attrs: map[string]string{"oa_message": "1"}},
		{Time: "not a time", Attrs: map[string]string{"oa_event": "rights.elevated.session", "program": "x"}},
	}}}
	old := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = old })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	panel := (&servicePanel{}).handler("test-key")
	r := panelRequest(t, panel, "/activity/elevated", nil)
	page := decodePanel[activityPage](t, r.Code, r.Body.Bytes())
	if page.Outcome != "page" || len(page.Events) != 1 {
		t.Fatal(page)
	}
	e := page.Events[0]
	if e.What != "Ran as administrator" || e.Result != "OpenAbstractions didn't ask" || e.Program != `C:\Program Files\Tool\tool.exe` || e.App == "" || e.At != 1794387600000 {
		t.Fatal(e)
	}
}

func TestHostRetirementActivityNamesAppAndHostWithoutUndo(t *testing.T) {
	apps, p := appPagePanel(t, false)
	program := apps.entries[0].Descriptor.Program
	const at = "2026-12-02T09:00:00Z"
	record := logwire.Record{Time: at, Msg: "Runtime record text", Attrs: map[string]string{
		"oa_event": "rights.host.removed", "program": program, "host": "model-host",
		"line": "fixture-line", "undo": `{"changes":[{}]}`, "requester": "command line",
	}}
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{
		Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{
			record,
			{Time: at, Attrs: map[string]string{"oa_event": "rights.host.removed", "program": program, "host": "host:invalid"}},
			{Time: at, Attrs: map[string]string{"oa_event": "rights.host.removed", "host": "model-host"}},
			{Time: "invalid date", Attrs: record.Attrs},
		},
	}}
	saved := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = saved })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	response := panelRequest(t, p.handler("test-key"), "/activity/elevated", nil)
	page := decodePanel[activityPage](t, response.Code, response.Body.Bytes())
	if page.Outcome != "page" || len(page.Events) != 1 {
		t.Fatal(page)
	}
	row := page.Events[0]
	if row.App != "Example <b>" || row.Program != program || row.Result != "" || row.Undo != nil ||
		row.What != "Example <b> can no longer use model-host, because model-host was removed." {
		t.Fatal(row)
	}
	if _, ok := recordedUndo(record); ok {
		t.Fatal("host retirement admitted a recorded Undo")
	}
	if sections := runtimeRecordSections(record); len(sections) != 1 || sections[0] != "elevated" {
		t.Fatal("host retirement did not select the Activity section", sections)
	}
}

func TestHostBindingMismatchActivityNamesAppAndHostWithoutUndo(t *testing.T) {
	apps, p := appPagePanel(t, false)
	program := apps.entries[0].Descriptor.Program
	record := logwire.Record{Time: "2026-12-02T09:00:00Z", Msg: "rights decision", Attrs: map[string]string{
		"oa_event": "host_binding_mismatch", "outcome": "not_granted", "program": program, "host": "model-host",
		"line": "fixture-line", "undo": `{"changes":[{}]}`,
	}}
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{
		Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{record},
	}}
	saved := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = saved })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	response := panelRequest(t, p.handler("test-key"), "/activity/elevated", nil)
	page := decodePanel[activityPage](t, response.Code, response.Body.Bytes())
	if len(page.Events) != 1 {
		t.Fatal(page)
	}
	row := page.Events[0]
	if row.App != "Example <b>" || row.Program != program || row.Undo != nil ||
		row.What != "Example <b> needs permission to use model-host again." || row.Result != "The model server changed" {
		t.Fatal(row)
	}
	if _, ok := recordedUndo(record); ok {
		t.Fatal("host binding mismatch admitted a recorded Undo")
	}
	if sections := runtimeRecordSections(record); len(sections) != 1 || sections[0] != "elevated" {
		t.Fatal("host binding mismatch did not select the Activity section", sections)
	}
}

// Another program's applied edit, commit or destroy call that changes an
// app's revision is one Activity line (ruling 2026-11-28 1.5). A replay, a
// call by the app itself, a propose or read call and a refused or no-op call
// write none. The command title comes from the app's live listing.
func TestActivityAppChangesShowOncePerRevision(t *testing.T) {
	rig := useSections(t)
	saved := sectionsCommands[3].Undoable
	sectionsCommands[3].Undoable = true
	t.Cleanup(func() { sectionsCommands[3].Undoable = saved })
	const agent = `C:\Users\person\AppData\Local\opencode\opencode.exe`
	self := rig.p.setupApps.(*appPageDirectory).entries[0].Descriptor.Program
	row := func(caller, command string, class appmodel.CommandClass, key, outcome, before, after string) logwire.Record {
		call := appmodel.CallRecord{Application: sectionsApp, Instance: "inst-a", Command: command,
			Class: &class, IdempotencyKey: key, Outcome: outcome, RevisionBefore: before, RevisionAfter: after}
		return logwire.Record{Time: "2026-11-13T08:00:00Z", Msg: "abstraction.facade/appmodel@1", Attrs: map[string]string{
			"operation": "application.command", "regarding": caller, "call_record": string(appmodel.EncodeCallRecord(&call)),
		}}
	}
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{
		row(agent, "job.refresh", appmodel.CommandClassEdit, "first", "applied", "r1", "r2"),
		row(agent, "job.refresh", appmodel.CommandClassEdit, "replay", "applied", "r1", "r2"),
		row(self, "job.refresh", appmodel.CommandClassEdit, "own", "applied", "r2", "r3"),
		row(agent, "job.suggest", appmodel.CommandClassPropose, "propose", "applied", "r3", "r4"),
		row(agent, "job.read", appmodel.CommandClassRead, "read", "applied", "r4", "r5"),
		row(agent, "job.refresh", appmodel.CommandClassEdit, "no-op", "applied", "r5", "r5"),
		row(agent, "job.refresh", appmodel.CommandClassEdit, "refused", "conflict", "r5", "r6"),
		row(agent, "job.stop", appmodel.CommandClassCommit, "stop", "applied", "r5", "r7"),
		row(agent, "job.gone", appmodel.CommandClassDestroy, "gone", "applied", "r7", "r8"),
	}}}
	old := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = old })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	r := panelRequest(t, rig.p.handler("test-key"), "/activity/elevated", nil)
	page := decodePanel[activityPage](t, r.Code, r.Body.Bytes())
	if page.Outcome != "page" || len(page.Events) != 3 {
		t.Fatal(page)
	}
	want := [][2]string{
		{"Changed Example <b>: Refresh <now>", "Applied"},
		{"Changed Example <b>: Stop", "Undo it in Example <b>"},
		{"Changed Example <b>: job.gone", "Applied"},
	}
	for i, e := range page.Events {
		if e.What != want[i][0] || e.Result != want[i][1] || e.Program != agent || e.Undo != nil {
			t.Fatal(i, e)
		}
	}
}

// An agent's open that the person allowed after the agent's call ended is one
// row attributed to the agent (architect ruling 2026-11-22).
func TestActivityOpenLaterRowNamesTheRequester(t *testing.T) {
	agent := `C:\Users\person\AppData\Local\opencode\opencode.exe`
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{
		{Time: "2026-11-22T09:00:00Z", Msg: "Opened an app after the person's Allow", Attrs: map[string]string{"oa_event": "applications.open.later", "program": agent, "application": "comfyui", "title": "ComfyUI", "outcome": "ready", "handle": "h"}},
		{Time: "2026-11-22T09:01:00Z", Msg: "Opened an app after the person's Allow", Attrs: map[string]string{"oa_event": "applications.open.later", "program": agent, "application": "comfyui", "title": "ComfyUI", "outcome": "forbidden", "reason": "blocked"}},
		{Time: "2026-11-22T09:02:00Z", Attrs: map[string]string{"oa_event": "applications.open.later", "program": ""}},
	}}}
	old := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = old })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	panel := (&servicePanel{}).handler("test-key")
	r := panelRequest(t, panel, "/activity/elevated", nil)
	page := decodePanel[activityPage](t, r.Code, r.Body.Bytes())
	if page.Outcome != "page" || len(page.Events) != 2 {
		t.Fatal(page)
	}
	opened, blocked := page.Events[0], page.Events[1]
	if opened.What != "Open ComfyUI after your Allow" || opened.Result != "Opened" || opened.Program != agent || opened.App == "" {
		t.Fatal(opened)
	}
	if blocked.Result != "Not opened: you blocked it" || blocked.Program != agent {
		t.Fatal(blocked)
	}
}

// A record the runtime set aside, and one it took back, are each one row
// attributed to OpenAbstractions (serve records_set_aside.go). The log line
// beside each and a record that names nothing write none.
func TestActivitySetAsideRecordsAreOneRowEach(t *testing.T) {
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{
		{Time: "2026-11-28T09:00:00Z", Msg: "Set aside a record OpenAbstractions couldn't read", Attrs: map[string]string{"oa_event": "records.set_aside", "store": "applications", "record": "broken", "reason": "applications: invalid descriptor"}},
		{Time: "2026-11-28T09:00:01Z", Msg: "applications: Set aside a record OpenAbstractions couldn't read: broken (applications: invalid descriptor)"},
		{Time: "2026-11-28T09:01:00Z", Msg: "Took back a record it had set aside", Attrs: map[string]string{"oa_event": "records.restored", "store": "applications", "record": "broken", "reason": "this version reads it"}},
		{Time: "2026-11-28T09:02:00Z", Attrs: map[string]string{"oa_event": "records.set_aside", "store": "applications"}},
	}}}
	old := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = old })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	panel := (&servicePanel{}).handler("test-key")
	r := panelRequest(t, panel, "/activity/elevated", nil)
	page := decodePanel[activityPage](t, r.Code, r.Body.Bytes())
	if page.Outcome != "page" || len(page.Events) != 2 {
		t.Fatal(page)
	}
	if e := page.Events[0]; e.App != "OpenAbstractions" || e.What != "Set aside broken in applications" || e.At != 1795856400000 {
		t.Fatal(e)
	}
	if e := page.Events[1]; e.App != "OpenAbstractions" || e.What != "Took back broken in applications" || e.Result != "Readable again" {
		t.Fatal(e)
	}
}

// The runtime's record of a registration refused for its name reads as an
// installer's refused registration, with the cause.
func TestRegistrationRefusedActivityReadsAsInstallerRefusal(t *testing.T) {
	_, p := appPagePanel(t, false)
	program := `C:\Users\p\AppData\Local\OtherMaker\b1\b1.exe`
	record := logwire.Record{Time: "2026-12-30T09:00:00Z", Msg: "B-1 is not connected", Attrs: map[string]string{
		"oa_event": "application.registration.refused", "app": "b1", "title": "B-1", "program": program,
		"cause": "only a program this OpenAbstractions trusts holds this name",
	}}
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{
		Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{record},
	}}
	saved := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = saved })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	response := panelRequest(t, p.handler("test-key"), "/activity/elevated", nil)
	page := decodePanel[activityPage](t, response.Code, response.Body.Bytes())
	if len(page.Events) != 1 {
		t.Fatal(page)
	}
	row := page.Events[0]
	// The row names the program by its own name; the claimed name is quoted.
	if row.App != "b1 (not registered)" || row.Program != program || row.What != "Its installer asked to connect it as \u201cB-1\u201d" ||
		row.Result != "Couldn't connect: only a program this OpenAbstractions trusts holds this name" {
		t.Fatal(row)
	}
	if sections := runtimeRecordSections(record); len(sections) != 1 || sections[0] != "elevated" {
		t.Fatal("a refused registration did not select the Activity section", sections)
	}
}
