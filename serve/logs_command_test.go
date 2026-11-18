package main

import (
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"bytes"
	"context"
	"errors"
	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-asks/go/typedpermission"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/listen"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-logging/go/logview"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"strings"
	"testing"
	"time"
)

type logsFixture struct {
	t      *testing.T
	calls  int
	record *wire.Record
	target wire.ApplicationLogTarget
}

func (f *logsFixture) Read(target wire.ApplicationLogTarget, cursor string, count, size int64) (wire.ApplicationLogPage, error) {
	f.calls++
	f.target = target
	if f.record != nil {
		return wire.ApplicationLogPage{Outcome: wire.HistoryPageOutcomePage, Next: "finite-end", AtEnd: true, Records: []wire.Record{*f.record, *f.record}}, nil
	}
	if cursor != "end" || count != 64 || size != 65536 {
		f.t.Fatal(cursor, count, size)
	}
	return wire.ApplicationLogPage{Outcome: wire.HistoryPageOutcomePage, Next: "bound-end", AtEnd: true}, nil
}
func (f *logsFixture) Observe(target wire.ApplicationLogTarget, cursor string, count, size, wait int64) (wire.ApplicationLogPage, error) {
	f.calls++
	if target != f.target || cursor != "bound-end" || count != 64 || size != 65536 || wait != 25000 {
		f.t.Fatal(target, cursor, count, size, wait)
	}
	return wire.ApplicationLogPage{Outcome: wire.HistoryPageOutcomeGap, Next: cursor}, nil
}
func TestLogsFollowExactTargetEndAndGap(t *testing.T) {
	f := &logsFixture{t: t}
	var output bytes.Buffer
	target := wire.ApplicationLogTarget{Selection: wire.ApplicationLogSelectionOneApp, Program: `C:\fixture\app.exe`}
	err := readLogs(t.Context(), f, f, target, logview.RecordFilter{}, true, &output, false)
	if err == nil || f.calls != 2 || !strings.Contains(output.String(), "History gap:") {
		t.Fatal(err, f.calls, output.String())
	}
}
func TestLogsHelpAndCancellation(t *testing.T) {
	var output bytes.Buffer
	if err := logsCommand([]string{"--help"}, &output, &output); err != nil || !strings.Contains(output.String(), "--follow") || !strings.Contains(output.String(), "registered application name") || strings.Contains(output.String(), "exact native program path") {
		t.Fatal(err, output.String())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := readLogs(ctx, nil, nil, wire.ApplicationLogTarget{}, logview.RecordFilter{}, false, &output, false); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestLogsCLIJSONUsesCanonicalRecordCodec(t *testing.T) {
	record := wire.Record{Schema: 1, Time: "2026-11-03T12:00:00Z", Level: 4, Msg: "fixture", Identity: []wire.Attestation{}, Attrs: map[string]string{"stage": "ready"}}
	fixture := &logsFixture{t: t, record: &record}
	var output bytes.Buffer
	filter, err := logview.Parse("", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := readLogs(t.Context(), fixture, nil, wire.ApplicationLogTarget{}, filter, false, &output, true); err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(output.Bytes()), []byte{'\n'})
	if len(lines) != 2 {
		t.Fatal("expected two JSON lines", output.String())
	}
	for _, line := range lines {
		decoded, err := wire.DecodeRecord(line)
		if err != nil || decoded.Msg != record.Msg || decoded.Attrs["stage"] != "ready" {
			t.Fatal(err, string(line))
		}
	}
}

func TestLogsFollowCallerAndApplicationForms(t *testing.T) {
	for _, v := range []struct {
		pos      []string
		app      string
		requests bool
		want     string
	}{{[]string{"follow"}, "", true, ""}, {[]string{"follow", "Notes"}, "", false, "Notes"}} {
		app, follow, err := logsSelection(v.pos, v.app, false, v.requests)
		if err != nil || !follow || app != v.want {
			t.Fatal(app, follow, err)
		}
	}
	for _, v := range []struct {
		pos      []string
		app      string
		requests bool
	}{{[]string{"follow", "Notes"}, "", true}, {[]string{"follow"}, "", false}, {[]string{"follow", "one", "two"}, "", false}} {
		if _, _, err := logsSelection(v.pos, v.app, false, v.requests); err == nil {
			t.Fatal(v)
		}
	}
}

type callerLogsFixture struct {
	t            *testing.T
	reads, waits int
}

func (f *callerLogsFixture) ReadAboutCaller(_ string, cursor string, count, size int64) (wire.ApplicationLogPage, error) {
	f.reads++
	if cursor != "end" || count != 64 || size != 65536 {
		f.t.Fatal(cursor, count, size)
	}
	return wire.ApplicationLogPage{Outcome: wire.HistoryPageOutcomePage, Next: "own-end", AtEnd: true}, nil
}
func (f *callerLogsFixture) ObserveAboutCaller(_ string, cursor string, count, size, wait int64) (wire.ApplicationLogPage, error) {
	f.waits++
	if cursor != "own-end" || wait != 25000 {
		f.t.Fatal(cursor, wait)
	}
	return wire.ApplicationLogPage{Outcome: wire.HistoryPageOutcomeGap, Next: cursor}, nil
}
func TestLogsCLIRequestsReuseBoundCallerReaderAndExplicitGap(t *testing.T) {
	f := &callerLogsFixture{t: t}
	pages := callerLogsHistory{reader: f}
	var out bytes.Buffer
	err := readLogs(t.Context(), pages, pages, wire.ApplicationLogTarget{}, logview.RecordFilter{}, true, &out, false)
	if err == nil || f.reads != 1 || f.waits != 1 || !strings.Contains(out.String(), "History gap") {
		t.Fatal(err, f, out.String())
	}
}

type logsContractFixture struct{}

func (logsContractFixture) Read(wire.ApplicationLogTarget, string, int64, int64) (wire.ApplicationLogPage, error) {
	return wire.ApplicationLogPage{Outcome: wire.HistoryPageOutcomePage, Next: "end", AtEnd: true, Records: []wire.Record{{Schema: 1, Msg: "abstraction.inference/chat@3", Attrs: map[string]string{"oa.load_ms": "12"}}, {Schema: 1, Msg: "abstraction.facade/appmodel@1"}}}, nil
}
func TestLogsCLIContractNarrowsAuthorizedPage(t *testing.T) {
	filter, err := logview.ParseContract("inference", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err = readLogs(t.Context(), logsContractFixture{}, nil, wire.ApplicationLogTarget{}, filter, false, &out, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "abstraction.inference/chat@3") || strings.Contains(out.String(), "abstraction.facade") {
		t.Fatal(out.String())
	}
}

// olderCallerReader is a reader@2 from before ObserveAboutCaller: it answers
// unknown_method, and its ReadAboutCaller page is empty at the end.
type olderCallerReader struct{ reads, observes int }

func (f *olderCallerReader) ReadAboutCaller(string, string, int64, int64) (wire.ApplicationLogPage, error) {
	f.reads++
	return wire.ApplicationLogPage{Outcome: wire.HistoryPageOutcomePage, Next: "own-end", AtEnd: true}, nil
}
func (f *olderCallerReader) ObserveAboutCaller(string, string, int64, int64, int64) (wire.ApplicationLogPage, error) {
	f.observes++
	return wire.ApplicationLogPage{}, &wire.ServiceError{Code: wire.ServiceErrorCodeUnknownMethod}
}

// An older reader@2 fails open: the follow reads once and pauses at most one
// second at the end instead of returning unknown_method or spinning.
func TestLogsCLIRequestsFollowAnOlderReaderWithoutObserve(t *testing.T) {
	f := &olderCallerReader{}
	pages := callerLogsHistory{reader: f, ctx: t.Context()}
	start := time.Now()
	page, err := pages.Observe(wire.ApplicationLogTarget{}, "own-end", 64, 65536, 25000)
	elapsed := time.Since(start)
	if err != nil || page.Outcome != wire.HistoryPageOutcomePage || page.Next != "own-end" || f.observes != 1 || f.reads != 1 {
		t.Fatal(page, err, f)
	}
	if elapsed < 900*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("an empty fallback page paused %v", elapsed)
	}
}

// The logs command reads the runtime's records under an application-log@1
// rule (ruling 2026-11-27). On not_permitted it asks the person through
// permission@1 on a real runtime's Asks book and reads once more when the
// person allows it. A refusal in the prompt leaves the read refused, with no retry.
func TestLogsCommandAsksForTheRuntimeLogAndRetriesOnce(t *testing.T) {
	// Each answer is given on a runtime of its own: the Asks book keeps a
	// refusal for the same effect.
	t.Run("refuse", func(t *testing.T) { logsConsentCase(t, "refuse", 1) })
	t.Run("allow", func(t *testing.T) { logsConsentCase(t, "allow", 2) })
}

func logsConsentCase(t *testing.T, option string, wantReads int) {
	options, _ := isolatedRuntime(t)
	if err := listen.CanEver(listen.Endpoint(options.endpoint), listen.Program); err != nil {
		t.Skipf("this platform's socket endpoint cannot carry Program proof: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-testWait(t):
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	t.Cleanup(func() {
		cancel()
		if err := awaitStopped(t, done, "runtime"); err != nil {
			t.Error(err)
		}
	})
	program := testProgram(t)
	if !runtimeLogTarget(program) {
		t.Fatal("the command's own image is not the runtime target")
	}
	local := client.Requirements{Scope: client.ScopeLocal}
	machine := fixtureMachine(t, listen.Endpoint(options.endpoint))
	questions, err := machine.ResolveAsksPermissionOperator(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := machine.ResolveRightsOperatorV2(t.Context(), local)
	if err != nil {
		t.Fatal(err)
	}
	permission := func(ctx context.Context) (*askswire.PermissionApplicationClient, error) { return machine.ResolveAsksPermission(ctx, local) }
	// answer is the person answering the command's question in the prompt.
	answer := func(option string) {
		for deadline := testWaitDeadline(t); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			page, err := questions.ListPermissionsContext(t.Context(), "", 64)
			if err != nil {
				t.Error(err)
				return
			}
			for _, record := range page.Records {
				if record.Key != asks.TypedPermissionKey || record.Option != "" {
					continue
				}
				details, err := typedpermission.ReadPermissionDetailsContext(t.Context(), questions, probeSelf().Account, record.ID, typedPermissionValidators())
				if err != nil || details.Effect == nil || len(details.Effect.Selections) != 1 {
					continue
				}
				if s := details.Effect.Selections[0]; s.Permission.Action != logstore.ApplicationLogReadAction || s.Permission.ResourceProfile != logstore.ApplicationLogResourceProfile {
					t.Errorf("the command asked for %+v", s)
					return
				}
				if answered, err := grants.AnswerPermissionQuestion(t.Context(), questions, policy, details.Effect.Subject.Account, record.ID, option); err != nil || option == "allow" && (answered.Edit == nil || answered.Edit.Outcome.String() != "applied") {
					t.Errorf("answer %s: %+v %v", option, answered, err)
				}
				return
			}
		}
		t.Error("the command's question never reached the Asks book")
	}

	reads := 0
	read := func() error {
		reads++
		if reads == 1 {
			return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: errLogsNotPermitted}
		}
		return nil
	}
	// The person's answer returns once its rule is saved, which may come
	// after the command already read the permit: the test waits for it.
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		answer(option)
	}()
	defer func() { <-answered }()
	var diagnostics bytes.Buffer
	waited, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	err = logsWithConsent(waited, read, permission, program, &diagnostics)
	if reads != wantReads {
		t.Fatalf("%d reads after %s: %v\n%s", reads, option, err, diagnostics.String())
	}
	if (err == nil) != (option == "allow") || option == "refuse" && !errors.Is(err, errLogsNotPermitted) {
		t.Fatalf("after %s: %v\n%s", option, err, diagnostics.String())
	}
	if !strings.Contains(diagnostics.String(), "Asking you to allow") {
		t.Fatalf("the command did not say it asked: %s", diagnostics.String())
	}
}
