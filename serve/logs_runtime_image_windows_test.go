package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const runtimeImageChildEnv = "OA_TEST_RUNTIME_IMAGE_READER"

// runtimeImageSecret is the private value the runtime's records carry.
const runtimeImageSecret = "ComfyUI: Wan 2.2 private label"

// runtimeImageRead is what the second process saw through one read path.
type runtimeImageRead struct {
	Outcome string
	Records int
	Private bool
}

// A second process started from the runtime's own image is an ordinary
// program for the runtime's records (logging LOG-P11 and LOG-P12; architect
// ruling 2026-11-27). This test process is the serving runtime: its image is
// the runtime's program and the logging service runs inside it. Under the
// installed rule set the second process reads not_permitted through reader@2
// Read, observer@2 Observe, ReadMemory and package@1. Through view@1 it reads
// the runtime's rows as its own program, the same held image, in every phase,
// with every private value removed. Under an
// application-log@1 rule it reads the records with every private value
// removed; after the person's typed block it reads not_permitted again. The
// serving runtime's own read over its own connection keeps the private values.
func TestRuntimeImageReadsTheRuntimeLogAsAnOrdinaryProgram(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	program := testProgram(t)
	folder := t.TempDir()
	r := testRights(t, t.TempDir())
	sink, closeSink, err := runtimeLogSink(filepath.Join(folder, "logging", "records.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeSink.Close() })
	id := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()%100000)
	options := host.Options{Endpoint: listen.Endpoint("ri-r-" + id), LogEndpoint: listen.Endpoint("ri-l-" + id), ConfigEndpoint: listen.Endpoint("ri-c-" + id), Sink: sink}
	// As runRuntime composes the logging policy and then installs. No Panel
	// is in the roster: the person's-viewer admission admits nobody here.
	asCLI := &runtimeRights{}
	gateByRights(&options, r.decider())
	options.LogApplicationHistoryPolicy.Person = asCLI.panelLogReads(options.LogHistoryPolicy)
	options.LogApplicationHistoryPolicy.RuntimeTargets = runtimeLogTargets(runtimeLogEmitter, func(err error) { t.Fatal(err) })
	if err := composeServingLog(&options, func(err error) { t.Fatal(err) }); err != nil {
		t.Fatal(err)
	}
	r.configure(&options, runtimeComposedActions(options))
	if err := r.install(options.RightsActions, installationRules(options, nil)); err != nil {
		t.Fatal(err)
	}
	subject := r.self()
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
		case <-testWait(t):
			t.Error("runtime did not stop")
		}
	})

	// The runtime's own records: a Memory line with its private label, as
	// the lease book writes it, and a foreign block naming a private path.
	runtimeEmitter, err := runtimeLogEmitter()
	if err != nil {
		t.Fatal(err)
	}
	runtimeLog, err := logstore.WithEmitter(sink.(*logstore.FileSink), runtimeEmitter)
	if err != nil {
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
	book.Label(comfy, held.Lease.ID, runtimeImageSecret)
	if err := runtimeLog.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(time.Now()), Level: logstore.LevelWarn, Msg: "foreign block",
		Attrs: map[string]string{"oa_event": "foreign.block", "path.private": runtimeImageSecret}}); err != nil {
		t.Fatal(err)
	}

	// The serving runtime reads its own records over its own connection with
	// their private values.
	machine := client.New(options.Endpoint)
	reader, err := machine.ResolveLoggingReaderV2(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: program}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		page, err := reader.WithContext(ctx).ReadMemory(target, "", 256, 1<<20, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		if page.Outcome != logwire.HistoryPageOutcomePage {
			t.Fatalf("the serving runtime's own ReadMemory: %s", page.Outcome)
		}
		if seen, _ := runtimeImageRecords(page.Records); seen {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the serving runtime's own read lost its private values: %+v", page.Records)
		}
	}

	second := func(phase string) map[string]runtimeImageRead {
		t.Helper()
		cmd := exec.CommandContext(ctx, program, "-test.run=^TestRuntimeImageSecondProcess$", "-test.v")
		cmd.Env = append(os.Environ(), runtimeImageChildEnv+"="+string(options.Endpoint))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: the second process: %v\n%s", phase, err, out)
		}
		_, line, ok := strings.Cut(string(out), "RUNTIME-IMAGE-READS ")
		if !ok {
			t.Fatalf("%s: the second process reported nothing:\n%s", phase, out)
		}
		line, _, _ = strings.Cut(line, "\n")
		reads := map[string]runtimeImageRead{}
		if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &reads); err != nil {
			t.Fatalf("%s: %v: %s", phase, err, line)
		}
		if len(reads) != 8 {
			t.Fatalf("%s: the second process read %d paths: %+v", phase, len(reads), reads)
		}
		return reads
	}
	// reader@1 and observer@1 read the whole history; the installation rule
	// that permits them names the runtime's program, and the second process
	// holds it only as an ordinary program.
	whole := func(phase string, reads map[string]runtimeImageRead) {
		t.Helper()
		for _, path := range []string{"reader@1 Read", "observer@1 Observe"} {
			if read := reads[path]; read.Outcome == "page" || read.Records != 0 || read.Private {
				t.Errorf("%s: the second process's %s read %+v", phase, path, read)
			}
			delete(reads, path)
		}
		// view@1 reads the runtime's rows as the reader's own program, the
		// same held image, with no rule and every private value removed.
		if read := reads["view"]; read.Outcome != "page" || read.Records == 0 || read.Private {
			t.Errorf("%s: the second process's view read %+v", phase, read)
		}
		delete(reads, "view")
	}
	refused := func(phase string) {
		t.Helper()
		reads := second(phase)
		whole(phase, reads)
		for path, read := range reads {
			if read.Outcome != "not_permitted" || read.Records != 0 || read.Private {
				t.Errorf("%s: the second process's %s read %+v", phase, path, read)
			}
		}
	}
	refused("installed rules")

	selection := rwire.PermissionSelection{
		Permission: rwire.PermissionKey{Action: logstore.ApplicationLogReadAction, ResourceProfile: logstore.ApplicationLogResourceProfile},
		Selector:   rwire.ResourceSelector{Kind: rwire.ResourceSelectorKindOne, Target: logwire.EncodeApplicationLogResource(&logwire.ApplicationLogResource{Program: identity.NormalizeSubjectProgram(program)})}}
	setRule := func(permit bool, why string) {
		t.Helper()
		current := r.policy.ReadSelectorRuleContext(ctx, subject, selection)
		edit, err := r.policy.SetSelectorRuleContext(ctx, current.Revision, rwire.SelectorRule{Subject: subject, Selection: selection, Permit: permit},
			rights.RuleEdit{By: subject, Why: why}, func() error { return nil })
		if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatalf("%s: %+v %v", why, edit, err)
		}
	}
	setRule(true, "the person allows the runtime's log")
	reads := second("application-log rule")
	whole("application-log rule", reads)
	for path, read := range reads {
		if read.Outcome != "page" || read.Records == 0 || read.Private {
			t.Errorf("application-log rule: the second process's %s read %+v", path, read)
		}
	}
	setRule(false, "the person blocks the runtime's log")
	refused("typed block")
}

// TestRuntimeImageSecondProcess is the second process of the runtime's image
// in TestRuntimeImageReadsTheRuntimeLogAsAnOrdinaryProgram. It reads the
// runtime's records through every read path and prints what it saw.
func TestRuntimeImageSecondProcess(t *testing.T) {
	endpoint := os.Getenv(runtimeImageChildEnv)
	if endpoint == "" {
		t.Skip("runs as the second process of TestRuntimeImageReadsTheRuntimeLogAsAnOrdinaryProgram")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	program := testProgram(t)
	machine := client.New(listen.Endpoint(endpoint))
	target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: program}
	reads := map[string]runtimeImageRead{}
	page := func(outcome logwire.HistoryPageOutcome, records []logwire.Record) runtimeImageRead {
		_, private := runtimeImageRecords(records)
		return runtimeImageRead{Outcome: outcome.String(), Records: len(records), Private: private}
	}
	reader, err := machine.ResolveLoggingReaderV2(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	read, err := reader.WithContext(ctx).Read(target, "", 256, 65536)
	if err != nil {
		t.Fatal(err)
	}
	reads["Read"] = page(read.Outcome, read.Records)
	observer, err := machine.ResolveLoggingObserverV2(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	observed, err := observer.WithContext(ctx).Observe(target, "", 256, 65536, 0)
	if err != nil {
		t.Fatal(err)
	}
	reads["Observe"] = page(observed.Outcome, observed.Records)
	memory, err := reader.WithContext(ctx).ReadMemory(target, "", 256, 1<<20, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	reads["ReadMemory"] = page(memory.Outcome, memory.Records)
	wholeReader, err := machine.ResolveLoggingReader(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	// reader@1 and observer@1 answer a refusal as a service error.
	history, err := wholeReader.WithContext(ctx).Read("", 256, 65536)
	reads["reader@1 Read"] = runtimeImageRead{Outcome: "refused"}
	if err == nil {
		_, private := runtimeImageRecords(history.Records)
		reads["reader@1 Read"] = runtimeImageRead{Outcome: history.Outcome.String(), Records: len(history.Records), Private: private}
	}
	wholeObserver, err := machine.ResolveLoggingObserver(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	observedWhole, err := wholeObserver.WithContext(ctx).Observe("", 256, 65536, 0)
	reads["observer@1 Observe"] = runtimeImageRead{Outcome: "refused"}
	if err == nil {
		_, private := runtimeImageRecords(observedWhole.Records)
		reads["observer@1 Observe"] = runtimeImageRead{Outcome: observedWhole.Outcome.String(), Records: len(observedWhole.Records), Private: private}
	}

	views, err := machine.ResolveLoggingView(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	view, err := views.WithContext(ctx).Read(logwire.ViewSelection{Programs: []string{program}, IncludeOA: true,
		Since: logwire.FormatTimestamp(time.Now().Add(-time.Hour))}, "", 256)
	if err != nil {
		t.Fatal(err)
	}
	var rows []logwire.Record
	for _, row := range view.Rows {
		rows = append(rows, row.Record)
	}
	viewRead := runtimeImageRead{Outcome: "page", Records: len(rows)}
	_, viewRead.Private = runtimeImageRecords(rows)
	if len(view.Refused) > 0 {
		viewRead.Outcome = "not_permitted"
	}
	reads["view"] = viewRead

	packages, err := machine.ResolveLoggingPackage(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	reads["package"] = runtimeImagePackage(t, packages.WithContext(ctx), program)
	reads["activity"] = runtimeImageActivity(t, endpoint, program)
	encoded, err := json.Marshal(reads)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("RUNTIME-IMAGE-READS %s\n", encoded)
}

func runtimeImageActivity(t *testing.T, endpoint, program string) runtimeImageRead {
	t.Helper()
	var output bytes.Buffer
	err := activityCommand([]string{"--app", program, "--json", "--endpoint", endpoint,
		"--runtime-program", program, "--timeout", "20s"}, &output, io.Discard)
	if err != nil {
		var refusal *oasetup.ExitError
		if !errors.As(err, &refusal) || refusal.Code != oasetup.ExitRefusedCall || output.Len() != 0 {
			t.Fatalf("Activity refusal: %s, %v", output.Bytes(), err)
		}
		return runtimeImageRead{Outcome: "not_permitted"}
	}
	lines := bytes.Split(bytes.TrimSpace(output.Bytes()), []byte{'\n'})
	if !bytes.HasPrefix(lines[len(lines)-1], []byte(`{"kind":"end","cursor":`)) {
		t.Fatalf("Activity emitted no end marker: %s", output.Bytes())
	}
	var records []logwire.Record
	for _, line := range lines[:len(lines)-1] {
		if bytes.HasPrefix(line, []byte(`{"kind":"page",`)) {
			continue
		}
		record, err := logwire.DecodeRecord(line)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, *record)
	}
	_, private := runtimeImageRecords(records)
	return runtimeImageRead{Outcome: "page", Records: len(records), Private: private}
}

// runtimeImagePackage prepares a package of the runtime's program, asking for
// private values, and reports whether the program was included and whether
// any member holds the private value.
func runtimeImagePackage(t *testing.T, packages *logwire.PackagerClient, program string) runtimeImageRead {
	t.Helper()
	prepared, err := packages.Prepare(logwire.PackageRequest{Programs: []string{program},
		Since: logwire.FormatTimestamp(time.Now().Add(-time.Hour)), Until: logwire.FormatTimestamp(time.Now()), PrivateValues: true})
	if err != nil || prepared.Outcome != logwire.PackageOutcomeAccepted {
		t.Fatalf("package: %+v %v", prepared, err)
	}
	var data []byte
	for offset := int64(0); ; {
		chunk, err := packages.Read(prepared.ID, offset, 10000)
		if err != nil {
			t.Fatal(err)
		}
		if chunk.Outcome == logwire.PackageReadOutcomePreparing {
			continue
		}
		if chunk.Outcome != logwire.PackageReadOutcomeData {
			t.Fatalf("package read: %s", chunk.Outcome)
		}
		data = append(data, chunk.Data...)
		offset += int64(len(chunk.Data))
		if chunk.EOF {
			break
		}
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	read := runtimeImageRead{Outcome: "not_permitted"}
	for _, member := range archive.File {
		f, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		read.Private = read.Private || bytes.Contains(content, []byte(runtimeImageSecret))
		if member.Name != "manifest.json" {
			continue
		}
		var manifest logwire.PackageManifest
		if err := json.Unmarshal(content, &manifest); err != nil {
			t.Fatal(err)
		}
		for _, item := range manifest.Programs {
			if item.State == logwire.PackageItemStateIncluded {
				read.Outcome, read.Records = "page", int(item.Count)
			}
		}
	}
	return read
}

// runtimeImageRecords reports whether records hold the runtime's two private
// records with their values, and whether any record carries a private key or
// the private value.
func runtimeImageRecords(records []logwire.Record) (both, private bool) {
	label, block := false, false
	for _, record := range records {
		for key, value := range record.Attrs {
			if strings.HasSuffix(key, ".private") || strings.Contains(value, runtimeImageSecret) {
				private = true
			}
		}
		label = label || record.Attrs["oa_event"] == "resource.label" && record.Attrs["label.private"] == runtimeImageSecret
		block = block || record.Attrs["oa_event"] == "foreign.block" && record.Attrs["path.private"] == runtimeImageSecret
	}
	return label && block, private
}
