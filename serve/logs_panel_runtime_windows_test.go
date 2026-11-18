package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The Activity page reads the runtime's message records and Memory lines with
// reader@2 Read and observer@2 Observe (logging LOG-P11, architect ruling
// 2026-11-27). The rights are the installed rule set: the runtime composes
// them and writes the operators' installation rules as its first start does,
// and nothing here writes the Panel a rule. On that rule set the Panel reads
// the runtime's records with their private values; the CLI, an operator
// outside the Panel roster whose image is not the runtime's, reads
// not_permitted, and so does a Panel read that a role change ends mid-wait; an app holding an
// application-log@1 rule on the runtime reads them without private values; a
// Panel read of another app reads not_permitted; and once the person blocks
// the runtime's log, the Panel reads not_permitted, a saved cursor included.
func TestInstalledPanelReadsRuntimeRecordsAsThePerson(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	// The runtime and another app are programs of their own; this test
	// program reads as the Panel, the CLI and an app.
	runtimeImage, otherImage := filepath.Join(folder, "openabstractions.exe"), filepath.Join(folder, "other.exe")
	for _, image := range []string{runtimeImage, otherImage} {
		if err := os.WriteFile(image, []byte(filepath.Base(image)), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	r := testRights(t, t.TempDir())
	sink, closeSink, err := runtimeLogSink(filepath.Join(folder, "logging", "records.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeSink.Close() })
	id := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()%100000)
	options := host.Options{Endpoint: listen.Endpoint("lp-r-" + id), LogEndpoint: listen.Endpoint("lp-l-" + id), ConfigEndpoint: listen.Endpoint("lp-c-" + id), Sink: sink}
	// The Panel roster is how the runtime admits the Panel's image; the CLI
	// has the same installation rules and is not in it.
	panel, err := openPanelImage(ctx, fileid.Self, program, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	asPanel := &runtimeRights{panels: panelRoster{images: []fileid.Handle{panel}, imagePaths: []string{program}}}
	t.Cleanup(asPanel.close)
	asCLI := &runtimeRights{}
	var current atomic.Pointer[runtimeRights]
	current.Store(asPanel)
	// As runRuntime composes the logging policy and then installs.
	gateByRights(&options, r.decider())
	history := options.LogHistoryPolicy
	options.LogApplicationHistoryPolicy.Person = func(ctx context.Context, peer *identity.Peer) error {
		return current.Load().panelLogReads(history)(ctx, peer)
	}
	options.LogApplicationHistoryPolicy.PersonTargets = runtimeLogTargets(func() (logstore.Emitter, error) { return programLogEmitter(runtimeImage) },
		func(err error) { t.Fatal(err) })
	r.configure(&options, runtimeComposedActions(options))
	if err := r.install(options.RightsActions, installationRules(options, nil)); err != nil {
		t.Fatal(err)
	}
	subject := r.self()
	if rules := installedRules(t, r); !slices.ContainsFunc(rules, func(rule rwire.PolicyRule) bool {
		return rule.Subject == subject && rule.Action == host.LogHistoryAction && rule.Resource == host.LogHistoryResource && rule.Permit
	}) {
		t.Fatalf("the installation wrote no whole-history rule: %+v", rules)
	}
	h, err := host.Listen(options)
	if err != nil {
		t.Fatal(err)
	}
	serving, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- h.Serve(serving) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("runtime did not stop")
		}
	})

	// The runtime's own records: a message record, as the message audit
	// writes it, and Memory lines, as the lease book writes them.
	runtimeEmitter, err := programLogEmitter(runtimeImage)
	if err != nil {
		t.Fatal(err)
	}
	runtimeLog, err := logstore.WithEmitter(sink.(*logstore.FileSink), runtimeEmitter)
	if err != nil {
		t.Fatal(err)
	}
	audit, err := newMessageAudit(runtimeLog)
	if err != nil {
		t.Fatal(err)
	}
	defer audit.close()
	now := time.Now().UnixMilli()
	if err := audit.append(&messageAuditEntry{Epoch: "e", Digest: "d", ID: "message-1", Account: runtimeEmitter.Account, From: "OpenCode", FromProgram: `C:\Tools\opencode.exe`,
		To: "app:claude", ToProgram: `C:\Tools\claude.exe`, Kind: "question", Outcome: "sent", At: now, ExpiresUnixMs: now + 3600000}); err != nil {
		t.Fatal(err)
	}
	const gib = int64(1) << 30
	in := instrument.NewFixed()
	in.Set(instrument.Card0, instrument.FixedResource{Capacity: 48 * gib})
	permit := func(context.Context, *identity.Peer, string, string) error { return nil }
	book, err := resourceservice.OpenBook(resourceservice.BookOptions{Table: resourceservice.NewTable(in, nil, time.Nanosecond), Hold: permit, Settle: time.Second,
		Log: slog.New(&recordHandler{sink: runtimeLog})})
	if err != nil {
		t.Fatal(err)
	}
	comfy := resourceservice.Subject{Program: `C:\Comfy\python.exe`, Account: runtimeEmitter.Account}
	held := book.Acquire(ctx, comfy, &identity.Peer{}, instrument.Card0, 20*gib, 0)
	if held.Lease == nil {
		t.Fatalf("the lease read %s", held.Outcome)
	}
	book.Label(comfy, held.Lease.ID, "ComfyUI: Wan 2.2")
	otherEmitter, err := programLogEmitter(otherImage)
	if err != nil {
		t.Fatal(err)
	}
	otherLog, err := logstore.WithEmitter(sink.(*logstore.FileSink), otherEmitter)
	if err != nil {
		t.Fatal(err)
	}
	if err := otherLog.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(time.Now()), Level: logstore.LevelWarn, Msg: "another app's record",
		Attrs: map[string]string{"path.private": `C:\Users\person\secret.txt`}}); err != nil {
		t.Fatal(err)
	}

	machine := client.New(options.Endpoint)
	reader, err := machine.ResolveLoggingReaderV2(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	observer, err := machine.ResolveLoggingObserverV2(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	runtimeTarget := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: runtimeImage}
	otherTarget := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: otherImage}
	read := func(target logwire.ApplicationLogTarget) (logwire.HistoryPageOutcome, []logwire.Record) {
		t.Helper()
		var records []logwire.Record
		for cursor := ""; ; {
			page, err := reader.WithContext(ctx).Read(target, cursor, 256, 65536)
			if err != nil {
				t.Fatal(err)
			}
			records = append(records, page.Records...)
			if page.Outcome != logwire.HistoryPageOutcomePage || page.AtEnd {
				return page.Outcome, records
			}
			cursor = page.Next
		}
	}
	observe := func(target logwire.ApplicationLogTarget) (logwire.HistoryPageOutcome, []logwire.Record) {
		t.Helper()
		page, err := observer.WithContext(ctx).Observe(target, "", 256, 65536, 0)
		if err != nil {
			t.Fatal(err)
		}
		return page.Outcome, page.Records
	}
	// messageAndLabel finds the message record and the Memory label record.
	messageAndLabel := func(records []logwire.Record) (message, label *logwire.Record) {
		for i := range records {
			switch {
			case records[i].Attrs["oa_message"] == "1" && records[i].Attrs["message_id"] == "message-1":
				message = &records[i]
			case records[i].Attrs["oa_event"] == "resource.label":
				label = &records[i]
			}
		}
		return message, label
	}

	// The Panel reads the runtime's records with their private values.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		outcome, records := read(runtimeTarget)
		if outcome != logwire.HistoryPageOutcomePage {
			t.Fatalf("the Panel's Read of the runtime's records: %s", outcome)
		}
		message, label := messageAndLabel(records)
		if message != nil && label != nil {
			if label.Attrs["label.private"] != "ComfyUI: Wan 2.2" || label.Attrs["holder.private"] != comfy.Program {
				t.Fatalf("the Panel's Memory line lost its private values: %v", label.Attrs)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the Panel never read the message and Memory records: %+v", records)
		}
	}
	outcome, records := observe(runtimeTarget)
	if message, label := messageAndLabel(records); outcome != logwire.HistoryPageOutcomePage || message == nil || label == nil || label.Attrs["label.private"] != "ComfyUI: Wan 2.2" {
		t.Fatalf("the Panel's Observe of the runtime's records: %s %+v", outcome, records)
	}
	// Another app's records are not the runtime's.
	if outcome, _ := read(otherTarget); outcome != logwire.HistoryPageOutcomeNotPermitted {
		t.Fatalf("the Panel's Read of another app: %s", outcome)
	}
	if outcome, _ := observe(otherTarget); outcome != logwire.HistoryPageOutcomeNotPermitted {
		t.Fatalf("the Panel's Observe of another app: %s", outcome)
	}

	// A Panel Observe waiting at the end is decided again after its wait:
	// once its caller is outside the Panel roster, it ends not_permitted.
	waited := make(chan logwire.ApplicationLogPage, 1)
	go func() {
		page, err := observer.WithContext(ctx).Observe(runtimeTarget, logstore.EndCursor, 256, 65536, 5000)
		if err != nil {
			t.Error(err)
		}
		waited <- page
	}()
	time.Sleep(300 * time.Millisecond)
	// The CLI holds the same installation rules and reads nothing this way.
	current.Store(asCLI)
	if err := runtimeLog.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(time.Now()), Level: logstore.LevelWarn, Msg: "written during the wait"}); err != nil {
		t.Fatal(err)
	}
	if page := <-waited; page.Outcome != logwire.HistoryPageOutcomeNotPermitted || len(page.Records) != 0 {
		t.Fatalf("the waiting Observe after the role change: %s %+v", page.Outcome, page.Records)
	}
	if outcome, _ := read(runtimeTarget); outcome != logwire.HistoryPageOutcomeNotPermitted {
		t.Fatalf("the CLI's Read of the runtime's records: %s", outcome)
	}
	if outcome, _ := observe(runtimeTarget); outcome != logwire.HistoryPageOutcomeNotPermitted {
		t.Fatalf("the CLI's Observe of the runtime's records: %s", outcome)
	}

	// An app the person allowed to read the runtime's log reads its records
	// without private values.
	// The person names the program; the rights owner captures its identity.
	selection := rwire.PermissionSelection{
		Permission: rwire.PermissionKey{Action: logstore.ApplicationLogReadAction, ResourceProfile: logstore.ApplicationLogResourceProfile},
		Selector:   rwire.ResourceSelector{Kind: rwire.ResourceSelectorKindOne, Target: logwire.EncodeApplicationLogResource(&logwire.ApplicationLogResource{Program: identity.NormalizeSubjectProgram(runtimeImage)})}}
	setRule := func(permit bool, why string) {
		t.Helper()
		current := r.policy.ReadSelectorRuleContext(ctx, subject, selection)
		edit, err := r.policy.SetSelectorRuleContext(ctx, current.Revision, rwire.SelectorRule{Subject: subject, Selection: selection, Permit: permit},
			rights.RuleEdit{By: subject, Why: why}, func() error { return nil })
		if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatalf("%s: %+v %v", why, edit, err)
		}
	}
	setRule(true, "the app reads the runtime's log")
	stripped := func(how string, outcome logwire.HistoryPageOutcome, records []logwire.Record) {
		t.Helper()
		message, label := messageAndLabel(records)
		if outcome != logwire.HistoryPageOutcomePage || message == nil || label == nil {
			t.Fatalf("the app's %s of the runtime's records: %s %+v", how, outcome, records)
		}
		for _, record := range records {
			for key := range record.Attrs {
				if strings.HasSuffix(key, ".private") {
					t.Errorf("the app's %s carries %s: %v", how, key, record.Attrs)
				}
			}
		}
	}
	outcome, records = read(runtimeTarget)
	stripped("Read", outcome, records)
	outcome, records = observe(runtimeTarget)
	stripped("Observe", outcome, records)

	// The person blocks the runtime's log for this program: the Panel's next
	// read is refused, from the start and from a cursor it saved before.
	current.Store(asPanel)
	saved, err := reader.WithContext(ctx).Read(runtimeTarget, "", 1, 65536)
	if err != nil || saved.Outcome != logwire.HistoryPageOutcomePage || saved.Next == "" {
		t.Fatalf("the Panel's Read before the block: %+v %v", saved, err)
	}
	setRule(false, "the person blocks the runtime's log")
	if page, err := reader.WithContext(ctx).Read(runtimeTarget, saved.Next, 256, 65536); err != nil || page.Outcome != logwire.HistoryPageOutcomeNotPermitted || len(page.Records) != 0 {
		t.Fatalf("the Panel's Read from a saved cursor after the block: %+v %v", page, err)
	}
	if outcome, _ := read(runtimeTarget); outcome != logwire.HistoryPageOutcomeNotPermitted {
		t.Fatalf("the Panel's Read after the block: %s", outcome)
	}
	if outcome, _ := observe(runtimeTarget); outcome != logwire.HistoryPageOutcomeNotPermitted {
		t.Fatalf("the Panel's Observe after the block: %s", outcome)
	}
}
