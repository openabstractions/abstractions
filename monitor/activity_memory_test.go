package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rwire "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The production path of the Memory lines: a real lease book writes its
// records under its program's emitter into a real runtime's log, as serve's
// runtime_resources.go composes it, and the Panel's /activity/memory reads
// them back through the runtime's logging reader@2 as the person's own log
// viewer, holding only its installation rule (logging LOG-P11). A
// confirmed yield reads as the freed sentence with both labels, the asker's
// label written after its yield, and a load foreign memory blocks reads as
// the foreign sentence.
func TestActivityMemoryReadsTheLeaseBookRecordsThroughReader2(t *testing.T) {
	sink, emitter := memoryLogsRuntime(t, true)
	runtimeLog, err := logstore.WithEmitter(sink, emitter)
	if err != nil {
		t.Fatal(err)
	}
	oldTarget := memoryActivityTarget
	t.Cleanup(func() { memoryActivityTarget = oldTarget })
	memoryActivityTarget = func(context.Context) (logwire.ApplicationLogTarget, error) {
		return logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: emitter.Program}, nil
	}
	signed := signedDescription
	t.Cleanup(func() { signedDescription = signed })
	signedDescription = func(program string) string {
		return map[string]string{`C:\Tools\opencode.exe`: "OpenCode", `C:\Ollama\ollama.exe`: "Ollama"}[program]
	}
	writeMemoryRecords(t, runtimeLog)

	panel := newTestPanel(t).handler("test-key")
	want := []string{
		"OpenAbstractions freed memory in ComfyUI (Wan 2.2) for LTX-2.5, which OpenCode asked for.",
		"Ollama holds 8 GB that OpenAbstractions doesn't manage. Unload it in Ollama, or close Ollama.",
	}
	var page activityPage
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		r := panelRequest(t, panel, "/activity/memory", nil)
		page = decodePanel[activityPage](t, r.Code, r.Body.Bytes())
		if len(page.Events) >= len(want) || time.Now().After(deadline) {
			break
		}
	}
	if page.Outcome != "page" || len(page.Events) != len(want) {
		t.Fatalf("%+v", page)
	}
	for i, e := range page.Events {
		if e.What != want[i] || e.App != "Memory" {
			t.Errorf("line %d = %+v, want %q", i, e, want[i])
		}
	}
	if e := page.Events[0]; e.Program != `C:\Tools\opencode.exe` || e.Also != `C:\Comfy\python.exe` {
		t.Errorf("the yield line names its asker and holder: %+v", e)
	}
	if e := page.Events[1]; e.Program != `C:\Blender\blender.exe` || e.Also != `C:\Ollama\ollama.exe` {
		t.Errorf("the foreign line names its asker and the foreign program: %+v", e)
	}
}

// writeMemoryRecords has a real lease book write into runtimeLog a confirmed
// yield from ComfyUI (Wan 2.2) to OpenCode (LTX-2.5) and a Blender load that
// Ollama's 8 GB blocks.
func writeMemoryRecords(t *testing.T, runtimeLog logstore.Sink) {
	t.Helper()
	const gib = int64(1) << 30
	in := instrument.NewFixed()
	in.Set(instrument.Card0, instrument.FixedResource{Capacity: 48 * gib})
	table := resourceservice.NewTable(in, nil, time.Nanosecond)
	permit := func(context.Context, *identity.Peer, string, string) error { return nil }
	book, err := resourceservice.OpenBook(resourceservice.BookOptions{Table: table, Hold: permit, Settle: 5 * time.Second,
		Log: slog.New(&memoryRecordHandler{sink: runtimeLog})})
	if err != nil {
		t.Fatal(err)
	}
	comfy := resourceservice.Subject{Program: `C:\Comfy\python.exe`, Account: "S-1-5-21-7-1001"}
	opencode := resourceservice.Subject{Program: `C:\Tools\opencode.exe`, Account: "S-1-5-21-7-1001"}
	blender := resourceservice.Subject{Program: `C:\Blender\blender.exe`, Account: "S-1-5-21-7-1001"}
	held := book.Acquire(context.Background(), comfy, &identity.Peer{}, instrument.Card0, 20*gib, 0)
	if held.Lease == nil {
		t.Fatalf("the holder read %s", held.Outcome)
	}
	in.Set(instrument.Card0, instrument.FixedResource{Capacity: 48 * gib,
		Samples: []instrument.Sample{{PID: 9, Program: comfy.Program, Account: comfy.Account, Amount: 20 * gib}}})
	book.Label(comfy, held.Lease.ID, "ComfyUI: Wan 2.2")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	go func() {
		cursor := ""
		for ctx.Err() == nil {
			page, err := book.Observe(ctx, comfy, cursor, 1000)
			if err != nil {
				return
			}
			cursor = page.Next
			if len(page.Requests) > 0 {
				in.Set(instrument.Card0, instrument.FixedResource{Capacity: 48 * gib})
				book.Answer(comfy, page.Requests[0].ID, rwire.YieldAnswerYielded, "")
				return
			}
		}
	}()
	got := book.Acquire(ctx, opencode, &identity.Peer{}, instrument.Card0, 40*gib, 20000)
	if got.Lease == nil {
		t.Fatalf("the asker read %s, asked %+v", got.Outcome, got.Asked)
	}
	book.Label(opencode, got.Lease.ID, "OpenCode: LTX-2.5")
	in.Set(instrument.Card0, instrument.FixedResource{Capacity: 48 * gib,
		Samples: []instrument.Sample{{PID: 7, Program: `C:\Ollama\ollama.exe`, Amount: 8 * gib}}})
	if out := book.Acquire(ctx, blender, &identity.Peer{}, instrument.Card0, 45*gib, 0); out.Outcome != rwire.AcquireOutcomeInsufficient {
		t.Fatalf("the blocked acquire read %s", out.Outcome)
	}
}

// Another app holding the application-log@1 rule on the runtime reads the
// Memory records without the programs, leases, labels and amounts in them.
// Another program's holdings are what table.read guards (resource RES-T4),
// and those values reach only the runtime and the person's own log viewer
// (logging LOG-P12). reader@2 Read and ReadMemory and observer@2 Observe each
// leave them out, and the event and its resource stay readable.
func TestAnotherAppReadsNoProgramFromTheMemoryRecords(t *testing.T) {
	sink, emitter := memoryLogsRuntime(t, false)
	runtimeLog, err := logstore.WithEmitter(sink, emitter)
	if err != nil {
		t.Fatal(err)
	}
	writeMemoryRecords(t, runtimeLog)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reader, err := panelMachine().ResolveLoggingReaderV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	observer, err := panelMachine().ResolveLoggingObserverV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: emitter.Program}
	names := []string{`C:\Comfy\python.exe`, `C:\Tools\opencode.exe`, `C:\Blender\blender.exe`, `C:\Ollama\ollama.exe`, "Wan 2.2", "LTX-2.5"}
	check := func(how string, outcome logwire.HistoryPageOutcome, records []logwire.Record) {
		t.Helper()
		if outcome != logwire.HistoryPageOutcomePage {
			t.Fatalf("%s read %s", how, outcome)
		}
		for _, record := range records {
			event := record.Attrs["oa_event"]
			if !strings.HasPrefix(event, "resource.") {
				continue
			}
			if event != memoryEventLabel && record.Attrs["resource"] != instrument.Card0 {
				t.Errorf("%s: the %s record lost its resource: %v", how, event, record.Attrs)
			}
			for key, value := range record.Attrs {
				switch key {
				case "oa_event", "resource", "took_ms":
				default:
					t.Errorf("%s: the %s record carries %s=%q to another app", how, event, key, value)
				}
				for _, name := range names {
					if strings.Contains(value, name) {
						t.Errorf("%s: the %s record names %q to another app", how, event, name)
					}
				}
			}
		}
		if n := countMemoryEvents(records); n != 3 {
			t.Errorf("%s read %d of the 3 Memory events: %v", how, n, records)
		}
	}
	var read []logwire.Record
	var outcome logwire.HistoryPageOutcome
	for deadline, cursor := time.Now().Add(10*time.Second), ""; ; time.Sleep(50 * time.Millisecond) {
		page, err := reader.WithContext(ctx).Read(target, cursor, 256, 65536)
		if err != nil {
			t.Fatal(err)
		}
		outcome, read, cursor = page.Outcome, append(read, page.Records...), page.Next
		if outcome != logwire.HistoryPageOutcomePage || page.AtEnd && countMemoryEvents(read) == 3 || time.Now().After(deadline) {
			break
		}
	}
	check("reader@2 Read", outcome, read)
	memory, err := reader.WithContext(ctx).ReadMemory(target, "", 256, 1<<20, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	check("reader@2 ReadMemory", memory.Outcome, memory.Records)
	observed, err := observer.WithContext(ctx).Observe(target, "", 256, 65536, 0)
	if err != nil {
		t.Fatal(err)
	}
	check("observer@2 Observe", observed.Outcome, observed.Records)
}

// countMemoryEvents counts the distinct Memory events among records.
func countMemoryEvents(records []logwire.Record) int {
	seen := map[string]bool{}
	for _, record := range records {
		switch event := record.Attrs["oa_event"]; event {
		case memoryEventLabel, memoryEventFreed, memoryEventForeign:
			seen[event] = true
		}
	}
	return len(seen)
}

// memoryLogsRuntime serves an isolated runtime whose logging service keeps a
// tiered store, gated by the shipped rights catalogue, and returns the store
// and the runtime's emitter. With person, this program is the Panel holding
// only the whole-history rule the installation writes for every operator
// program, written here because this package cannot reach serve's
// installation (serve's TestInstalledPanelReadsRuntimeRecordsAsThePerson
// runs it), and the runtime names it the person's own log
// viewer for the runtime's own records, as serve's panelLogReads and
// runtimeLogTargets do (LOG-P11). Without person, this program is another
// app that holds an application-log@1 rule on the runtime.
func memoryLogsRuntime(t *testing.T, person bool) (*logstore.FileSink, logstore.Emitter) {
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
	runtimeImage, err := logstore.PrepareApplicationResource(filepath.Join(root, "openabstractions.exe"))
	if err != nil {
		t.Fatal(err)
	}
	panelConfigRuntimeWith(t, func(o *host.Options) {
		o.Sink = sink
		o.LogApplicationHistoryPolicy = host.ApplicationHistoryPolicyFromRights(policy)
		if person {
			o.LogApplicationHistoryPolicy.Person = host.HistoryPolicyFromRights(policy)
			o.LogApplicationHistoryPolicy.RuntimeTargets = func(context.Context) []logwire.ApplicationLogResource {
				return []logwire.ApplicationLogResource{runtimeImage}
			}
		}
	})
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	account, err := principal.Account()
	if err != nil {
		t.Fatal(err)
	}
	emitter := logstore.Emitter{Version: 1, Account: account, Program: runtimeImage.Program, Key: runtimeImage.CapturedFileKey}
	self := exploreSelf()
	subject := rightswire.Subject{Account: self.Account, Program: self.Program}
	if person {
		if err := policy.Set(subject, host.LogHistoryAction, host.LogHistoryResource, true); err != nil {
			t.Fatal(err)
		}
		return sink, emitter
	}
	selection := rightswire.PermissionSelection{
		Permission: rightswire.PermissionKey{Action: logstore.ApplicationLogReadAction, ResourceProfile: logstore.ApplicationLogResourceProfile},
		Selector: rightswire.ResourceSelector{Kind: rightswire.ResourceSelectorKindOne,
			Target: logwire.EncodeApplicationLogResource(&logwire.ApplicationLogResource{Program: identity.NormalizeSubjectProgram(runtimeImage.Program)})}}
	ctx := context.Background()
	read := policy.ReadSelectorRuleContext(ctx, subject, selection)
	edit, err := policy.SetSelectorRuleContext(ctx, read.Revision, rightswire.SelectorRule{Subject: subject, Selection: selection, Permit: true},
		rights.RuleEdit{By: subject, Why: "the app reads the runtime's log"}, func() error { return nil })
	if err != nil || edit.Outcome != rightswire.PolicyEditOutcomeApplied {
		t.Fatalf("allow the app to read the runtime's log: %+v %v", edit, err)
	}
	return sink, emitter
}

// memoryRecordHandler writes each slog record to sink as one record, as
// serve's recordHandler writes the lease book's records to the runtime's log.
type memoryRecordHandler struct{ sink logstore.Sink }

func (h *memoryRecordHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *memoryRecordHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *memoryRecordHandler) WithGroup(string) slog.Handler            { return h }
func (h *memoryRecordHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]string{}
	r.Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.String(); return true })
	return h.sink.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(r.Time), Level: logstore.Level(r.Level), Msg: r.Message, Attrs: attrs})
}

// memoryReader is a reader@2 that serves one page of records and then the
// end, and counts the reads.
type memoryReader struct {
	records []logwire.Record
	cursors []string
}

func (m *memoryReader) Read(_ logwire.ApplicationLogTarget, cursor string, _, _ int64) (logwire.ApplicationLogPage, error) {
	m.cursors = append(m.cursors, cursor)
	if cursor == "" {
		return logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, Records: m.records, Next: "end-1", AtEnd: true}, nil
	}
	return logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, Next: cursor, AtEnd: true}, nil
}

// replaceMemoryHistory serves reader for program in place of the runtime.
func replaceMemoryHistory(t *testing.T, program string, reader messageHistoryReader, err error) {
	t.Helper()
	oldTarget, oldReader := memoryActivityTarget, memoryActivityReader
	t.Cleanup(func() { memoryActivityTarget, memoryActivityReader = oldTarget, oldReader })
	memoryActivityTarget = func(context.Context) (logwire.ApplicationLogTarget, error) {
		return logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: program}, err
	}
	memoryActivityReader = func(context.Context) (messageHistoryReader, error) { return reader, nil }
}

// memoryTestRecord is one resource record as the person's viewer reads it:
// resource is public, and every other fact is a private value (RES-L10).
func memoryTestRecord(at, event string, facts map[string]string) logwire.Record {
	attrs := map[string]string{"oa_event": event}
	for key, value := range facts {
		if key != "resource" {
			key += ".private"
		}
		attrs[key] = value
	}
	return logwire.Record{Time: at, Msg: "lease event", Attrs: attrs}
}

// The Memory lines' wording (architect rulings 3 and 5, 2026-11-12): a
// confirmed yield is one sentence naming both labels, an asker label written
// after its yield still names the asker, and memory no lease covers reads as
// the foreign sentence. A lease with no label reads by its signed
// FileDescription (R35 item 5), else by its file name with one log line, and
// a record with no program reads "a program on this computer". Labels and
// other events add no line. A second answer reads on from the first one's
// cursor and keeps the lines it read.
func TestActivityMemoryLinesFromTheResourceRecords(t *testing.T) {
	comfy, opencode := `C:\Comfy\python.exe`, `C:\Tools\opencode.exe`
	reader := &memoryReader{records: []logwire.Record{
		memoryTestRecord("2026-11-12T09:00:00Z", "resource.label", map[string]string{"lease": "card-1", "holder": comfy, "label": "ComfyUI: Wan 2.2"}),
		memoryTestRecord("2026-11-12T09:01:00Z", "resource.acquired", map[string]string{"asker": comfy, "lease": "card-1", "resource": "card:0", "amount": "1"}),
		memoryTestRecord("2026-11-12T09:02:00Z", "resource.freed", map[string]string{"holder": comfy, "lease": "card-1", "label": "ComfyUI: Wan 2.2", "asker": opencode, "asker_lease": "card-2", "resource": "card:0", "amount": "21474836480"}),
		memoryTestRecord("2026-11-12T09:02:01Z", "resource.label", map[string]string{"lease": "card-2", "holder": opencode, "label": "OpenCode: LTX-2.5"}),
		memoryTestRecord("2026-11-12T09:03:00Z", "resource.freed", map[string]string{"holder": "render_worker.ExE", "lease": "card-3", "asker": opencode, "asker_lease": "card-4", "resource": "card:0", "amount": "1"}),
		memoryTestRecord("2026-11-12T09:04:00Z", "resource.freed", map[string]string{"holder": comfy, "lease": "card-1", "asker": opencode, "asker_lease": "card-5", "resource": "card:0", "amount": "1"}),
		memoryTestRecord("2026-11-12T09:04:01Z", "resource.label", map[string]string{"lease": "card-5", "holder": opencode, "label": "OpenCode"}),
		memoryTestRecord("2026-11-12T09:05:00Z", "resource.foreign", map[string]string{"asker": comfy, "holder": `C:\Ollama\ollama.exe`, "resource": "card:0", "amount": "21474836480"}),
		memoryTestRecord("2026-11-12T09:06:00Z", "resource.freed", map[string]string{"lease": "card-6", "asker": opencode, "asker_lease": "card-7", "resource": "card:0", "amount": "1"}),
		memoryTestRecord("2026-11-12T09:06:01Z", "resource.label", map[string]string{"lease": "card-7", "holder": opencode, "label": "OpenCode: LTX-2.5"}),
		memoryTestRecord("2026-11-12T09:07:00Z", "resource.foreign", map[string]string{"asker": comfy, "resource": "card:0", "amount": "21474836480"}),
		memoryTestRecord("not a time", "resource.freed", map[string]string{"holder": comfy, "asker": opencode}),
	}}
	replaceMemoryHistory(t, `C:\oa\openabstractions.exe`, reader, nil)
	signed := signedDescription
	t.Cleanup(func() { signedDescription = signed })
	signedDescription = func(program string) string {
		return map[string]string{opencode: "OpenCode", `C:\Ollama\ollama.exe`: "Ollama"}[program]
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	panel := (&servicePanel{}).handler("test-key")
	want := []string{
		"OpenAbstractions freed memory in ComfyUI (Wan 2.2) for LTX-2.5, which OpenCode asked for.",
		"OpenAbstractions freed memory in Render_worker for OpenCode.",
		"OpenAbstractions freed memory in ComfyUI (Wan 2.2) for OpenCode.",
		"Ollama holds 20 GB that OpenAbstractions doesn't manage. Unload it in Ollama, or close Ollama.",
		"OpenAbstractions freed memory in a program on this computer for LTX-2.5, which OpenCode asked for.",
		"A program on this computer holds 20 GB that OpenAbstractions doesn't manage.",
	}
	for range 2 {
		r := panelRequest(t, panel, "/activity/memory", nil)
		page := decodePanel[activityPage](t, r.Code, r.Body.Bytes())
		if page.Outcome != "page" || len(page.Events) != len(want) {
			t.Fatalf("%+v", page)
		}
		for i, e := range page.Events {
			if e.What != want[i] || e.App != "Memory" || e.Result != "" {
				t.Errorf("line %d = %+v, want %q", i, e, want[i])
			}
		}
		if e := page.Events[0]; e.Program != opencode || e.Also != comfy || e.At != 1794474120000 {
			t.Errorf("the yield line names its asker and holder: %+v", e)
		}
		if e := page.Events[3]; e.Program != comfy || e.Also != `C:\Ollama\ollama.exe` {
			t.Errorf("the foreign line names its asker and the foreign program: %+v", e)
		}
	}
	if strings.Join(reader.cursors, ",") != ",end-1" {
		t.Errorf("the second answer read from %q", reader.cursors)
	}
	if n := strings.Count(logged.String(), "named by its file"); n != 1 || !strings.Contains(logged.String(), "render_worker.ExE") {
		t.Errorf("the file-name fallback logs once, for render_worker: %q", logged.String())
	}
}

// A read that fails lists nothing and logs one line: Memory lines are
// display data.
func TestActivityMemoryReadFailureListsNothing(t *testing.T) {
	replaceMemoryHistory(t, `C:\oa\openabstractions.exe`, &memoryReader{}, errors.New("no runtime"))
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	panel := (&servicePanel{}).handler("test-key")
	r := panelRequest(t, panel, "/activity/memory", nil)
	page := decodePanel[activityPage](t, r.Code, r.Body.Bytes())
	if page.Outcome != "page" || len(page.Events) != 0 {
		t.Fatalf("%+v", page)
	}
	if n := strings.Count(logged.String(), "memory lines unavailable"); n != 1 {
		t.Fatalf("logged %q", logged.String())
	}
}

// The Device page's foreign-memory sentence names a program with no title by
// its file stem; /card/table logs that once per program, and a titled,
// leased or small row logs nothing.
func TestCardForeignNamedByFileLogsOnce(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	untitled, titled := `C:\Games\renderer.exe`, `C:\Ollama\ollama.exe`
	resources := []cardResourceState{{Resource: "card:0", Holders: []cardHolder{
		{Program: untitled, Amount: 2 << 30, Evidence: cardEvidenceVerified},
		{Program: titled, Amount: 2 << 30, Evidence: cardEvidenceVerified},
		{Program: `C:\Comfy\python.exe`, Amount: 2 << 30, Evidence: cardEvidenceVerified, Lease: "card-1"},
		{Program: `C:\Edge\msedge.exe`, Amount: 1 << 20, Evidence: cardEvidenceVerified},
	}}}
	titles := map[string]string{titled: "Ollama"}
	logForeignNamedByFile(resources, titles)
	logForeignNamedByFile(resources, titles)
	if n := strings.Count(logged.String(), "named by its file"); n != 1 || !strings.Contains(logged.String(), "renderer.exe") {
		t.Fatalf("%q", logged.String())
	}
}

// R35 review: a lease label names the app only for a program without a
// registered title or signed description, and never with a reserved title.
// A signed program is named by its description whatever its label says.
func TestMemoryLabelCannotNameAnotherApp(t *testing.T) {
	signed := signedDescription
	t.Cleanup(func() { signedDescription = signed })
	signedDescription = func(program string) string {
		return map[string]string{`C:\Tools\opencode.exe`: "OpenCode"}[program]
	}
	names := &programTitler{}
	got := freedSentence(names, `C:\Tools\opencode.exe`, "ComfyUI: Wan 2.2", `C:\Other\tool.exe`, "OpenAbstractions: LTX-2.5")
	if strings.Contains(got, "ComfyUI") || strings.Contains(got, "for LTX-2.5, which OpenAbstractions") {
		t.Fatalf("a label renamed a program: %q", got)
	}
	if !strings.Contains(got, "in OpenCode (Wan 2.2)") {
		t.Fatalf("the signed holder lost its name: %q", got)
	}
	if got := memoryAppName(names, `C:\Comfy\python.exe`, "ComfyUI"); got != "ComfyUI" {
		t.Fatalf("a nameless program's label app = %q", got)
	}
}

// A person's Free memory, Try again and Delete partial file read as one
// line each in the owner's words: who, what, and on which item.
func TestActivityLinesForPanelActs(t *testing.T) {
	opencode := `C:\Tools\opencode.exe`
	reader := &memoryReader{records: []logwire.Record{
		memoryTestRecord("2026-11-12T09:00:00Z", "resource.unloaded", map[string]string{"asker": opencode, "holder": `C:\oa\engine.exe`, "label": "OpenCode: Qwen4 35B Heretic", "amount": "24266928947"}),
		memoryTestRecord("2026-11-12T09:01:00Z", "download.restarted", map[string]string{"asker": opencode, "label": "Flux Dev", "amount": "0"}),
		memoryTestRecord("2026-11-12T09:02:00Z", "download.partial_deleted", map[string]string{"asker": "", "label": "Whisper Large", "amount": "1610612736"}),
	}}
	replaceMemoryHistory(t, `C:\oa2\openabstractions.exe`, reader, nil)
	signed := signedDescription
	t.Cleanup(func() { signedDescription = signed })
	signedDescription = func(program string) string { return map[string]string{opencode: "OpenCode"}[program] }

	r := panelRequest(t, (&servicePanel{}).handler("test-key"), "/activity/memory", nil)
	page := decodePanel[activityPage](t, r.Code, r.Body.Bytes())
	want := []string{"OpenCode freed 22.6 GB: Qwen4 35B Heretic", "OpenCode started again: Flux Dev", "The Panel deleted 1.5 GB: Whisper Large"}
	if len(page.Events) != len(want) {
		t.Fatalf("%+v", page)
	}
	for i, e := range page.Events {
		if e.What != want[i] {
			t.Errorf("line %d = %q, want %q", i, e.What, want[i])
		}
	}
}
