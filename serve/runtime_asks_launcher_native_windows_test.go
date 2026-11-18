//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// TestAnsweringPermissionPeer holds a test connection open for native identity
// capture. It makes no RPC and has no access to the test's policy or Book.
func TestAnsweringPermissionPeer(t *testing.T) {
	endpoint := os.Getenv("OA_ANSWERING_PERMISSION_TEST_ENDPOINT")
	if endpoint == "" {
		return
	}
	conn, err := listen.Dial(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var release [1]byte
	if _, err := io.ReadFull(conn, release[:]); err != nil {
		t.Fatal(err)
	}
}

func TestNativeAnsweringPermissionRefusesConnector(t *testing.T) {
	f := newAnswererFixture(t)
	launcherProgram := copyTestBinary(t, "fixture-answering-launcher")
	launcher := rwire.Subject{Account: f.answerer.Account, Program: identity.NormalizeSubjectProgram(launcherProgram)}
	identified := launcherIdentified
	// This test image carries no vendor signature. Keep native process
	// custody and identify only the launcher used by this fixture.
	launcherIdentified = func(parent *identity.Peer, program string) bool {
		return oasetup.SamePrograms(program, launcher.Program) || identified(parent, program)
	}
	t.Cleanup(func() { launcherIdentified = identified })
	record := f.ask(t, launcher, asks.AnswerAction, rights.MetaScopeApps)
	if edit := f.enroll(t, launcher); edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(edit)
	}
	before := f.revision(t)
	program := copyTestBinary(t, "oa-claude-integration")
	endpoint := listen.Endpoint(fmt.Sprintf("answering-permission-%d-%d", os.Getpid(), endpointSeq.Add(1)))
	listener, err := listen.Listen(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
	defer cancel()
	launch, err := json.Marshal([]string{program, "-test.run=^TestAnsweringPermissionPeer$", "-test.count=1"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, launcherProgram)
	cmd.Env = append(os.Environ(), agentLauncherEnv+"="+string(launch), "OA_ANSWERING_PERMISSION_TEST_ENDPOINT="+endpoint)
	var diagnostic bytes.Buffer
	cmd.Stdout, cmd.Stderr = &diagnostic, &diagnostic
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	type accepted struct {
		conn listen.Conn
		err  error
	}
	ready := make(chan accepted, 1)
	go func() {
		conn, err := listener.Accept()
		ready <- accepted{conn, err}
	}()
	var conn listen.Conn
	select {
	case outcome := <-ready:
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		conn = outcome.conn
	case err := <-done:
		t.Fatal("native peer ended before capture", err, diagnostic.String())
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer conn.Close()
	pin, err := conn.Bind()
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	peer, err := pin.Peer()
	if err != nil {
		t.Fatal(err)
	}
	if who, err := f.a.answererOf(ctx, peer); err != nil || !oasetup.SamePrograms(who.connector, program) ||
		who.subject.Account != launcher.Account || !oasetup.SamePrograms(who.subject.Program, launcher.Program) {
		t.Fatal("fixture did not bind the connector and launcher", who, err)
	}
	var options host.Options
	f.a.configure(&options)
	if options.QuestionResponderAdmission == nil {
		t.Fatal("runtime did not configure responder caller admission")
	}
	if err := options.QuestionResponderAdmission(ctx, peer); !errors.Is(err, asks.ErrAnswererForbidden) {
		t.Fatal("runtime responder admission did not refuse the bound connector", err)
	}
	if options.QuestionResponderRefusal == nil || !options.QuestionResponderRefusal(peer, false) {
		t.Fatal("runtime did not refuse the connector by identity before the roles refresh")
	}
	intent := askswire.PermissionIntent{RequestKey: "answering-permission", Selection: &rwire.PermissionSelection{
		Permission: rwire.PermissionKey{Action: asks.AnswerAction, ResourceProfile: rights.LegacyExactResourceProfile},
		Selector:   rwire.ResourceSelector{Kind: rwire.ResourceSelectorKindOne, Target: []byte(rights.MetaScopeApps)},
	}}
	prepared, err := f.a.preparePermission(ctx, peer, intent)
	if err != nil || prepared.Outcome != askswire.PermissionOutcomeForbidden || prepared.Joined != nil || prepared.Revision != "" {
		t.Fatal(prepared, err)
	}
	observed, err := f.a.observePermission(ctx, peer, record)
	if err != nil || observed.Outcome != askswire.PermissionOutcomeForbidden || observed.Answer != nil || observed.PolicyRevision != "" {
		t.Fatal(observed, err)
	}
	if enrolled, err := f.a.responderEnrolled(ctx, peer); enrolled || !errors.Is(err, asks.ErrAnswererForbidden) {
		t.Fatal(enrolled, err)
	}
	if decision := f.a.requestAnswering(ctx, peer); decision.Outcome != rwire.DecisionOutcomeForbidden {
		t.Fatal(decision)
	}
	entries, _, err := f.a.book.ApplicationHistoryScoped()
	if err != nil || len(entries) != 1 || entries[0].Record.ID != record.ID || !entries[0].Record.Pending() || f.revision(t) != before {
		t.Fatal("connector changed the question or policy", entries, err)
	}
	if _, err := conn.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err, diagnostic.String())
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

// TestResponderWaitRecordsScriptHostLauncher exercises the stock runtime and
// verifies the origin of the diagnostic through the normal log reader. The
// script host starts an inert connector which reads Wait twice as itself.
func TestResponderWaitRecordsScriptHostLauncher(t *testing.T) {
	options := gatedRuntime(t)
	program := testProgram(t)
	view, launcherPID := waitAsScriptHostsConnector(t, options)
	rows := launcherRefusalRows(t, options)
	if len(rows) != 1 {
		t.Fatalf("two Wait calls from one connector wrote %d records: %+v", len(rows), rows)
	}
	row := rows[0]
	if !identity.SameSubjectProgram(row.Program, identity.CanonicalProgramPath(program)) {
		t.Fatalf("refusal was attributed to %q, want the runtime", row.Program)
	}
	attrs := row.Record.Attrs
	if attrs["reason"] != launcherForeignCode || attrs["connector_pid"] != strconv.Itoa(view.PID) || attrs["launcher_pid"] != strconv.Itoa(launcherPID) {
		t.Fatalf("wrong runtime refusal facts: %+v", attrs)
	}
	child, childErr := time.Parse(time.RFC3339Nano, attrs["connector_start"])
	parent, parentErr := time.Parse(time.RFC3339Nano, attrs["launcher_start"])
	if childErr != nil || parentErr != nil || !parent.Before(child) {
		t.Fatalf("invalid runtime process births: %+v", attrs)
	}
	if len(attrs) != 6 || attrs["oa_event"] != launcherRefusalEvent {
		t.Fatalf("unexpected runtime refusal fields: %+v", attrs)
	}
	checkNoWaitQuestion(t, options)
}

// An ordinary native caller with no enrollment is forbidden without a
// launcher diagnostic. This does not stand in for an identified connector
// launcher, which requires a separate suitable native launcher.
func TestResponderWaitMissingEnrollmentWritesNoLauncherRefusal(t *testing.T) {
	options := gatedRuntime(t)
	caller := copyTestBinary(t, "oa-responder-not-enrolled")
	checkWaitForbidden(t, runHelper(t, caller, options, "wait", "wait"))
	if rows := launcherRefusalRows(t, options); len(rows) != 0 {
		t.Fatalf("missing enrollment wrote launcher refusals: %+v", rows)
	}
	checkNoWaitQuestion(t, options)
}

func TestResponderWaitRefusesWhenLauncherLogWriteFails(t *testing.T) {
	options := gatedRuntime(t)
	original := runtimeDiag.Load()
	if original == nil {
		t.Fatal("the isolated runtime has no active diagnostic sink")
	}
	var attempts atomic.Int32
	failed := &runtimeDiagnostics{
		emitter: original.emitter,
		admit: func(record logstore.Record, emitter logstore.Emitter) error {
			if record.Attrs["oa_event"] == launcherRefusalEvent {
				attempts.Add(1)
				return errors.New("test launcher diagnostic sink rejected the record")
			}
			return original.admit(record, emitter)
		},
	}
	if !runtimeDiag.CompareAndSwap(original, failed) {
		t.Fatal("the isolated runtime's diagnostic sink changed")
	}
	t.Cleanup(func() {
		if !runtimeDiag.CompareAndSwap(failed, original) {
			t.Error("the isolated runtime's diagnostic sink changed")
		}
	})
	waitAsScriptHostsConnector(t, options)
	if got := attempts.Load(); got != 1 {
		t.Fatalf("two Wait refusals attempted %d writes to the failed sink", got)
	}
	if rows := launcherRefusalRows(t, options); len(rows) != 0 {
		t.Fatalf("a rejected write appeared in the runtime log: %+v", rows)
	}
	checkNoWaitQuestion(t, options)
}

func waitAsScriptHostsConnector(t *testing.T, options runtimeFlags) (responderWaitView, int) {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	program := testProgram(t)
	args, err := json.Marshal([]string{options.endpoint, filepath.Clean(program), "wait"})
	if err != nil {
		t.Fatal(err)
	}
	connector := copyTestBinary(t, "oa-claude-integration")
	cmd := exec.CommandContext(ctx, systemPowerShell, "-NoProfile", "-NonInteractive", "-EncodedCommand",
		encodedCommand(`& $env:OA_A1_TEST_CHILD '-test.run=^TestAsksResponderHelper$'; exit $LASTEXITCODE`))
	cmd.Env = append(os.Environ(), "OA_A1_TEST_CHILD="+connector, "OA_RESPONDER_HELPER=wait", "OA_RESPONDER_ARGS="+string(args))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("script-host fixture: %v\n%s", err, stderr.String())
	}
	return checkWaitForbidden(t, output), cmd.Process.Pid
}

func checkWaitForbidden(t *testing.T, data []byte) responderWaitView {
	t.Helper()
	var view responderWaitView
	if err := json.Unmarshal(data, &view); err != nil {
		t.Fatalf("Responder Wait fixture printed %q: %v", data, err)
	}
	if view.PID <= 0 || !slices.Equal(view.Outcomes, []string{"forbidden", "forbidden"}) {
		t.Fatalf("Responder Wait outcomes: %+v", view)
	}
	return view
}

func launcherRefusalRows(t *testing.T, options runtimeFlags) []logwire.ViewRow {
	t.Helper()
	var out, diagnostics bytes.Buffer
	if err := logsCommand([]string{"--endpoint", options.endpoint, "--timeout", runtimeWait.String(), "--json", "--source", "oa", "--text", launcherRefusalMessage}, &out, &diagnostics); err != nil {
		t.Fatalf("logs: %v\n%s", err, diagnostics.String())
	}
	var rows []logwire.ViewRow
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line != "" {
			row, err := logwire.DecodeViewRow([]byte(line))
			if err != nil {
				t.Fatalf("log row %q: %v", line, err)
			}
			rows = append(rows, *row)
		}
	}
	return rows
}

func checkNoWaitQuestion(t *testing.T, options runtimeFlags) {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	operator, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	page, err := operator.ListQuestionsContext(ctx, "", 64)
	if err != nil || page.Outcome.String() != "page" || len(page.Records) != 0 {
		t.Fatalf("Responder Wait question book: %+v %v", page, err)
	}
}
