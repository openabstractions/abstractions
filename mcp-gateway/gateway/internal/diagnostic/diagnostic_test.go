package diagnostic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
)

// callerSpan is a creating caller's remaining time in the budget test.
const callerSpan = time.Minute

func diagnosticFixture(t *testing.T) (*Diagnostic, context.Context, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	if err := privatedir.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d := New(testCaller(t), dir, program)
	if d == nil {
		t.Fatal("diagnostic unavailable")
	}
	t.Cleanup(d.close)
	return d, context.WithValue(context.Background(), key{}, d), dir
}

func TestAgentDiagnosticFirstCauseAndAbruptUnknown(t *testing.T) {
	d, ctx, dir := diagnosticFixture(t)
	rows := Read(ctx, dir)
	if len(rows) != 1 || rows[0].Phase != "started" || rows[0].Cause != "unproved" {
		t.Fatal(rows)
	}
	d.observe("admission_end", "inbox_forbidden")
	d.observe("stdio_end", "completed")
	rows = Read(ctx, dir)
	if len(rows) != 1 || rows[0].Phase != "admission_end" || rows[0].Cause != "inbox_forbidden" {
		t.Fatal(rows)
	}
	if rows[0].PID != os.Getpid() || len(rows[0].ImageSHA256) != 64 {
		t.Fatal(rows)
	}
}

func TestBindingDiagnosticUsesClosedVocabularyWithoutAuthority(t *testing.T) {
	d, ctx, dir := diagnosticFixture(t)
	for _, next := range []Binding{
		{Stage: "awaiting_start", Result: "none", Reason: "invalid_child_session"},
		{Stage: "start", Result: "pending", Reason: "none"},
		{Stage: "start", Result: "unavailable", Reason: "receiver_inbox_forbidden"},
		{Stage: "end", Result: "retired", Reason: "none"},
	} {
		ObserveBinding(ctx, next.Stage, next.Result, next.Reason)
		rows := Read(ctx, dir)
		if len(rows) != 1 || rows[0].Binding == nil || *rows[0].Binding != next || rows[0].Established || rows[0].WatchHealth != nil {
			t.Fatalf("diagnostic changed native/host proof: %+v", rows)
		}
	}
	before := *d.record.Binding
	for _, bad := range []Binding{
		{Stage: "private session", Result: "observed", Reason: "none"},
		{Stage: "start", Result: "observed", Reason: "private error"},
		{Stage: "start", Result: "unavailable", Reason: "receiver_inbox_private token"},
		{Stage: "end", Result: "observed", Reason: "none"},
	} {
		ObserveBinding(ctx, bad.Stage, bad.Result, bad.Reason)
		if *d.record.Binding != before || validRows([]Record{{PID: d.record.PID, ImageSHA256: d.record.ImageSHA256, Phase: "started", Cause: "unproved", Binding: &bad}}) {
			t.Fatal("open vocabulary retained", bad)
		}
	}
	d.observe("stdio_end", "eof")
	ObserveBinding(ctx, "start", "observed", "none")
	if *d.record.Binding != before {
		t.Fatal("late lifecycle changed terminal snapshot")
	}
}

func TestAgentDiagnosticReceivingUsesExistingBoundedSnapshot(t *testing.T) {
	d, ctx, dir := diagnosticFixture(t)
	thread := "11111111-1111-4111-8111-111111111111"
	nativeContext := "native-11111111111111111111111111111111"
	ObserveReceiving(ctx, "unavailable_missing_thread_metadata", "", nativeContext)
	rows := Read(ctx, dir)
	if len(rows) != 1 || rows[0].Receiving == nil || rows[0].Receiving.Reason != "missing_thread_metadata" || rows[0].Receiving.QueueAttempts != 0 {
		t.Fatal(rows)
	}
	for _, event := range []string{"selecting_cli", "watching", "queue_attempt", "queue_accepted", "watching"} {
		ObserveReceiving(ctx, event, thread, nativeContext)
	}
	for _, event := range []string{"recovering_unknown", "recovering_unavailable"} {
		ObserveReceiving(ctx, event, thread, nativeContext)
		if got := Read(ctx, dir)[0].Receiving; got.Stage != "recovering" || got.Reason != event {
			t.Fatal(got)
		}
	}
	ObserveReceiving(ctx, "watching", thread, nativeContext)
	rows = Read(ctx, dir)
	r := rows[0].Receiving
	if r.Stage != "watching" || r.Thread != thread || r.Context != nativeContext || r.QueueAttempts != 1 || r.QueueResult != "accepted" {
		t.Fatal(r)
	}
	before := *r
	ObserveReceiving(ctx, "secret arbitrary error output", thread, nativeContext)
	ObserveReceiving(ctx, "watching", "private injected text", nativeContext)
	ObserveReceiving(ctx, "watching", "22222222-2222-4222-8222-222222222222", nativeContext)
	if got := Read(ctx, dir)[0].Receiving; *got != before {
		t.Fatal("untrusted or foreign diagnostic changed snapshot", got)
	}
	ObserveReceiving(ctx, "queue_attempt", thread, nativeContext)
	ObserveReceiving(ctx, "cli_unavailable", "", nativeContext)
	ObserveReceiving(ctx, "queue_unknown", thread, nativeContext)
	d.observe("presence_end", "inbox_forbidden")
	ObserveReceiving(ctx, "unavailable_connection_closed", "", nativeContext)
	rows = Read(ctx, dir)
	r = rows[0].Receiving
	if rows[0].Phase != "presence_end" || rows[0].Cause != "inbox_forbidden" || r.Reason != "cli_unavailable" || r.QueueAttempts != 2 || r.QueueResult != "unknown" {
		t.Fatal(rows)
	}
	raw, err := os.ReadFile(filepath.Join(dir, Name))
	if err != nil || len(raw) > 16<<10 || bytes.Contains(raw, []byte("secret")) {
		t.Fatal(err, string(raw))
	}
	for _, name := range []string{"receiving", "queue_attempts", "queue_result"} {
		if !bytes.Contains(raw, []byte(name)) {
			t.Fatal("missing bounded receiving field", name)
		}
	}
}

func TestAgentDiagnosticReceivingRejectsOpenVocabularyAndInvalidLabels(t *testing.T) {
	base := Record{PID: 1, ImageSHA256: strings.Repeat("a", 64), Phase: "started", Cause: "unproved"}
	for _, bad := range []Receiving{
		{Stage: "secret", Reason: "none", QueueResult: "none"},
		{Stage: "unavailable", Reason: "raw vendor output", QueueResult: "none"},
		{Stage: "watching", Reason: "none", QueueResult: "none"},
		{Stage: "unavailable", Reason: "none", Thread: "arbitrary model text", QueueResult: "none"},
		{Stage: "unavailable", Reason: "none", QueueResult: "accepted"},
		{Stage: "unavailable", Reason: "none", QueueAttempts: 1000001, QueueResult: "unknown"},
	} {
		row := base
		row.Receiving = &bad
		if validRows([]Record{row}) {
			t.Fatal("invalid receiving metadata admitted", bad)
		}
	}
}

func TestAgentDiagnosticReceivingRetainsMissingMetadataStop(t *testing.T) {
	_, ctx, dir := diagnosticFixture(t)
	thread := "11111111-1111-4111-8111-111111111111"
	nativeContext := "native-11111111111111111111111111111111"
	for _, event := range []string{"selecting_cli", "watching", "unavailable_missing_thread_metadata", "observation_unavailable", "unavailable_connection_closed"} {
		ObserveReceiving(ctx, event, thread, nativeContext)
	}
	rows := Read(ctx, dir)
	if len(rows) != 1 || rows[0].Receiving == nil || rows[0].Receiving.Stage != "stopped" || rows[0].Receiving.Reason != "missing_thread_metadata" {
		t.Fatal(rows)
	}
}

// A presence loss is counted and named on the row, and the row keeps its
// phase: the connection lives on, so the loss is not an end.
func TestAgentDiagnosticPresenceLossIsNotAnEnd(t *testing.T) {
	_, ctx, dir := diagnosticFixture(t)
	Loss(ctx, errors.New("synthetic detail must not be persisted"), false)
	first := Read(ctx, dir)
	if len(first) != 1 || first[0].LastLossGate != "source" {
		t.Fatal("source loss gate unavailable", first)
	}
	Loss(ctx, &chatpresence.InboxOutcomeError{Outcome: msg.OutcomeHeld}, true)
	Readmitted(ctx)
	rows := Read(ctx, dir)
	if len(rows) != 1 || rows[0].Phase != "started" || rows[0].Losses != 2 || rows[0].Readmitted != 1 || rows[0].LastLoss != "inbox_held" || rows[0].LastLossGate != "canonical" {
		t.Fatal(rows)
	}
	raw, err := os.ReadFile(filepath.Join(dir, Name))
	if err != nil || strings.Contains(string(raw), "synthetic detail") {
		t.Fatal("loss detail persisted", err)
	}
	rows[0].LastLossGate = "untrusted arbitrary detail"
	if validRows(rows) {
		t.Fatal("diagnostic loss gate accepted an open vocabulary")
	}
}

// A row whose process ended without recording an end is marked gone by the
// next helper's write, and gone probes are evicted before live connections.
func TestAgentDiagnosticMarksGoneHelpers(t *testing.T) {
	d, ctx, dir := diagnosticFixture(t)
	own := d.record
	gone := own
	gone.PID, gone.Established = 1, false
	gone.Birth = "2001-01-01T00:00:00Z"
	raw, _ := json.Marshal([]Record{gone})
	if err := os.WriteFile(filepath.Join(dir, Name), raw, 0600); err != nil {
		t.Fatal(err)
	}
	d.persist()
	rows := Read(ctx, dir)
	wantGone := birth() != ""
	if len(rows) != 2 || rows[0].Gone != wantGone || rows[1].Gone {
		t.Fatal(rows)
	}
	if victim := victim([]Record{{Phase: "started", Established: true}, {Phase: "started"}, {Phase: "started", Gone: true}}); victim != 2 {
		t.Fatal("gone probe not evicted first", victim)
	}
}

func TestAgentDiagnosticBoundedAndUntrustedRead(t *testing.T) {
	d, ctx, dir := diagnosticFixture(t)
	for i := 1; i <= 25; i++ {
		d.record.PID = i
		d.persist()
	}
	rows := Read(ctx, dir)
	if len(rows) != 16 {
		t.Fatal(len(rows))
	}
	rows[0].Cause = "sensitive injected text"
	raw, _ := json.Marshal(rows)
	if err := os.WriteFile(filepath.Join(dir, Name), raw, 0600); err != nil {
		t.Fatal(err)
	}
	// The injected row is left out; the rows this build understands remain.
	got := Read(ctx, dir)
	if len(got) != 15 {
		t.Fatal(len(got))
	}
	for _, row := range got {
		if row.Cause == "sensitive injected text" {
			t.Fatal("injected cause read back")
		}
	}
	if got := New(context.Background(), filepath.Join(dir, "missing"), "missing"); got != nil {
		got.close()
		t.Fatal("missing state accepted")
	}
	var absent *Diagnostic
	absent.observe("stdio_end", "completed")
	absent.close()
}

// A helper its host starts has no caller deadline and keeps the ordinary write
// budget. A caller with a deadline, such as a test under host load, lets each
// write use what remains of it, and never less than the ordinary budget.
func TestAgentDiagnosticWriteBudgetDerivesFromCreatingCaller(t *testing.T) {
	if got := writeBudget(time.Time{}, attempt); got != attempt {
		t.Fatal("no caller deadline", got)
	}
	if got := writeBudget(time.Now().Add(-time.Second), finalBudget); got != finalBudget {
		t.Fatal("expired caller deadline", got)
	}
	if got := writeBudget(time.Now().Add(callerSpan), attempt); got < callerSpan*5/6 || got > callerSpan {
		t.Fatal("caller deadline", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), testBound(t))
	defer cancel()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := privatedir.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	d := New(ctx, dir, program)
	if d == nil {
		t.Fatal("diagnostic unavailable")
	}
	defer d.close()
	if want, _ := ctx.Deadline(); !d.deadline.Equal(want) {
		t.Fatal("record lost its creating caller's deadline", d.deadline, want)
	}
	if host := New(context.Background(), filepath.Join(t.TempDir(), "missing"), program); host != nil {
		host.close()
		t.Fatal("missing state accepted")
	}
}

// A final verdict sets receiving to stopped/admission_refused, also when the
// receiver had already stopped for another
// reason, and the parked receiver writes nothing afterwards.

// The source and chat presences both park on a final verdict; the helper
// writes one stderr line.

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestReadTakesAnOlderHelpersBindingKey(t *testing.T) {
	d, ctx, dir := diagnosticFixture(t)
	written, _ := json.Marshal([]Record{{PID: d.record.PID, ImageSHA256: d.record.ImageSHA256, Phase: "started", Cause: "unproved",
		Binding: &Binding{Stage: "end", Result: "ended", Reason: "none"}}})
	old := strings.Replace(string(written), `"binding":`, `"older_binding":`, 1)
	if err := os.WriteFile(filepath.Join(dir, Name), []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	rows := Read(ctx, dir, "older_binding")
	if len(rows) != 1 || rows[0].Binding == nil || rows[0].Binding.Result != "ended" {
		t.Fatalf("older helper row: %+v", rows)
	}
	raw, _ := json.Marshal(rows[0])
	if strings.Contains(string(raw), "older") || !strings.Contains(string(raw), `"binding":`) {
		t.Fatalf("written keys: %s", raw)
	}
}
