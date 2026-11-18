package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// turnOnRecord is a turn_on connection mark of account acct, made at ms.
func turnOnRecord(ms int64) connectionRecord {
	m := selfMark{Kind: "agent", Program: appProgram("agent"), ProgramKey: "key", RegistrationRevision: agentBasisRevision,
		Agent: &applicationAgentMark{Account: "acct", Binding: strings.Repeat("cd", 32), State: "enrolled", AnsweredMs: ms, Basis: agentBasisTurnOn, TurnedOnBy: appProgram("panel"), TurnedOnRevision: agentBasisRevision}}
	return connectionRecord{Mark: &m, AtMs: ms}
}

func questionAt(ms int64) selfMark {
	m := enrolledQuestionMark("")
	m.Agent.AnsweredMs = ms
	return m
}

func readable(at map[string]int64) removalFacts {
	f := removalFacts{at: map[string]time.Time{}, readable: true}
	for name, ms := range at {
		f.at[name] = time.UnixMilli(ms)
	}
	return f
}

// ninetyZeroAccepts is 0.9.0's check of self-registered.json (serve at
// 5cb45882b3): every field must be one 0.9.0 knows, and an enrolled mark
// carries the question the person answered.
func ninetyZeroAccepts(t *testing.T, raw []byte) {
	t.Helper()
	for _, field := range []string{`"basis"`, `"turned_on_by"`, `"turned_on_revision"`, `"install"`, `"Basis"`, `"TurnedOnBy"`, `"Install"`} {
		if bytes.Contains(raw, []byte(field)) {
			t.Fatalf("self-registered.json holds %s, a field 0.9.0 refuses: %s", field, raw)
		}
	}
	marks := map[string]selfMark{}
	if err := decodeApplicationSelfMarks(raw, &marks); err != nil {
		t.Fatalf("self-registered.json fails the strict decode: %v", err)
	}
	for name, m := range marks {
		if m.Agent == nil {
			continue
		}
		a := m.Agent
		if a.State == "enrolled" && (m.Question == "" || a.AnsweredBy != asks.AnsweredByOperator || a.AnsweredMs <= 0) {
			t.Fatalf("0.9.0 refuses the enrolled mark of %s: %+v", name, a)
		}
		if a.KeptRelease != nil && a.KeptRelease.Question == "" {
			t.Fatalf("0.9.0 refuses the kept release of %s", name)
		}
	}
}

// Turn on writes its mark to connections.json, and self-registered.json
// keeps only what 0.9.0 accepts.
func TestSelfRegisteredFilePassesNinetyZeroRules(t *testing.T) {
	run := agent1478Fixture(t)
	agent1478Register(t, run, "agent", run.f.answerer.Program)
	got := run.d.enrollByTurnOn(run.ctx, run.f.panel, "agent", "", placeTurnOn{}, func() error { return nil })
	if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("turn on: %+v", got)
	}
	raw, err := os.ReadFile(filepath.Join(run.d.dir, selfRegisteredFile))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if raw != nil {
		ninetyZeroAccepts(t, raw)
	}
	records := run.d.readConnections(run.ctx)
	if r := records["agent"]; r.Mark == nil || r.Mark.Agent.basis() != agentBasisTurnOn || r.AtMs <= 0 {
		t.Fatalf("connections.json: %+v", records)
	}
	if m := installMark(run); m.Agent == nil || m.Agent.basis() != agentBasisTurnOn {
		t.Fatalf("the view lost the Turn on: %+v", m.Agent)
	}
}

// A Turn off made in 0.9.0 is newer than the Turn on in connections.json,
// and it wins; the stale mark is deleted at start.
func TestNinetyZeroTurnOffWinsOverOlderTurnOn(t *testing.T) {
	merged, stale, withheld := mergeConnectionMarks(map[string]selfMark{}, map[string]connectionRecord{"agent": turnOnRecord(10)}, readable(map[string]int64{"agent": 20}))
	if _, on := merged["agent"]; on || len(stale) != 1 || withheld["agent"] {
		t.Fatalf("merged %v stale %v withheld %v", merged, stale, withheld)
	}
	// Equal times: the removal wins.
	merged, _, _ = mergeConnectionMarks(map[string]selfMark{}, map[string]connectionRecord{"agent": turnOnRecord(20)}, readable(map[string]int64{"agent": 20}))
	if _, on := merged["agent"]; on {
		t.Fatal("a Turn on at the time of the Turn off admits")
	}
	// A question answered in 0.9.0 after the Turn on counts.
	merged, _, _ = mergeConnectionMarks(map[string]selfMark{"agent": questionAt(30)}, map[string]connectionRecord{"agent": turnOnRecord(10)}, readable(nil))
	if m := merged["agent"]; m.Agent == nil || m.Agent.basis() != agentBasisQuestion {
		t.Fatalf("the newer question lost: %+v", m.Agent)
	}
}

// The removal is written first. A crash before self-registered.json is
// written leaves the old question mark older than the removal, and the app
// reads off.
func TestCrashBetweenClearWritesLeavesTheAppOff(t *testing.T) {
	merged, stale, _ := mergeConnectionMarks(map[string]selfMark{"agent": questionAt(10)}, map[string]connectionRecord{}, readable(map[string]int64{"agent": 11}))
	if _, on := merged["agent"]; on || len(stale) != 1 {
		t.Fatalf("merged %v stale %v", merged, stale)
	}
	merged, _, _ = mergeConnectionMarks(map[string]selfMark{}, map[string]connectionRecord{"agent": turnOnRecord(10)}, readable(map[string]int64{"agent": 11}))
	if _, on := merged["agent"]; on {
		t.Fatal("a Turn on older than the removal admits")
	}
}

// While the removal records cannot be read, no turn_on or install mark
// admits and none is deleted; a question mark still admits. Records older
// than the time a damaged removal file was set aside stay withheld, and a
// fresh Turn on admits.
func TestUnreadableRemovalStillWithholds(t *testing.T) {
	merged, stale, withheld := mergeConnectionMarks(map[string]selfMark{"asked": questionAt(5)}, map[string]connectionRecord{"agent": turnOnRecord(10)}, removalFacts{at: map[string]time.Time{}})
	if _, on := merged["agent"]; on || !withheld["agent"] || len(stale) != 0 {
		t.Fatalf("merged %v stale %v withheld %v", merged, stale, withheld)
	}
	if _, on := merged["asked"]; !on {
		t.Fatal("a question mark stopped admitting")
	}
	facts := readable(nil)
	facts.setAside = time.UnixMilli(15)
	records := map[string]connectionRecord{"old": turnOnRecord(10), "fresh": turnOnRecord(16)}
	merged, _, withheld = mergeConnectionMarks(map[string]selfMark{}, records, facts)
	if _, on := merged["old"]; on || !withheld["old"] {
		t.Fatal("a mark older than the set-aside removals admits")
	}
	if _, on := merged["fresh"]; !on {
		t.Fatal("a Turn on after the set-aside does not admit")
	}
}

// The same through the files: an unreadable removed.json leaves the
// connection record on disk and out of the view.
func TestUnreadableRemovalFileAdmitsNoNewBasis(t *testing.T) {
	state := t.TempDir()
	d, err := openApplications(t.Context(), state, "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	r := turnOnRecord(10)
	raw, _ := json.Marshal(map[string]connectionRecord{"agent": r})
	writeFileT(t, filepath.Join(d.dir, connectionsFile), raw)
	writeFileT(t, filepath.Join(d.removalsFolder(), applicationRemovalsFile), []byte("{broken"))
	if view := d.viewMarks(context.Background(), nil); view.marks["agent"].Agent != nil || !view.withheld["agent"] {
		t.Fatalf("view: %+v", view)
	}
	if err := d.clearConnectionMarksOf(context.Background(), map[string]selfMark{}, d.viewMarks(context.Background(), nil).withheld); err != nil {
		t.Fatal(err)
	}
	if d.readConnections(context.Background())["agent"].Mark == nil {
		t.Fatal("a write deleted a withheld record")
	}
}

// One unreadable entry in either file reads as not connected for that app,
// with its bytes kept, and the start goes on. A whole file that cannot be
// read is moved aside.
func TestUnknownMarkReadsNotConnectedAndStartGoesOn(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "applications")
	good, _ := json.Marshal(turnOnRecord(10))
	writeFileT(t, filepath.Join(dir, connectionsFile), []byte(`{"agent":`+string(good)+`,"other":{"mark":{"kind":"agent","agent":{"basis":"later"}}}}`))
	writeFileT(t, filepath.Join(dir, selfRegisteredFile), []byte(`{"broken":{"kind":"agent","agent":{"state":"enrolled","basis":"later"}}}`))
	d, err := openApplications(t.Context(), state, "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatalf("the start stopped: %v", err)
	}
	if _, on := d.unconfirmed["other"]; on {
		t.Fatal("an unknown basis reads connected")
	}
	if _, on := d.unconfirmed["broken"]; on {
		t.Fatal("an unreadable self-registered entry reads connected")
	}
	if m := d.unconfirmed["agent"]; m.Agent == nil || m.Agent.basis() != agentBasisTurnOn {
		t.Fatalf("the readable record was lost: %+v", d.unconfirmed)
	}
	if err := d.setConnectionMark(context.Background(), "agent", nil, &notNowEntry{Program: "p", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, connectionsFile))
	if !bytes.Contains(raw, []byte(`"later"`)) {
		t.Fatalf("a write dropped the unreadable record: %s", raw)
	}
	writeFileT(t, filepath.Join(dir, selfRegisteredFile), []byte("not json"))
	if _, err := openApplications(t.Context(), state, "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }); err != nil {
		t.Fatalf("an unreadable file stopped the start: %v", err)
	}
	if aside, _ := filepath.Glob(filepath.Join(dir, selfRegisteredFile+".unreadable-*")); len(aside) != 1 {
		t.Fatalf("the unreadable file was not kept aside: %v", aside)
	}
}

// A clock that stepped back never orders a new Turn on before the Turn off
// it follows.
func TestTurnOnAfterAClockStepFollowsTheTurnOff(t *testing.T) {
	state := t.TempDir()
	d, err := openApplications(t.Context(), state, "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	removed := time.UnixMilli(5_000_000)
	raw, _ := json.Marshal(applicationRemovals{Removals: []applicationRemoval{{Application: "agent", RemovedAt: removed}}})
	writeFileT(t, filepath.Join(d.removalsFolder(), applicationRemovalsFile), raw)
	d.now = func() time.Time { return removed.Add(-time.Hour) }
	r := turnOnRecord(1)
	if err := d.setConnectionMark(context.Background(), "agent", r.Mark, nil); err != nil {
		t.Fatal(err)
	}
	if at := d.readConnections(context.Background())["agent"].AtMs; at != removed.UnixMilli()+1 {
		t.Fatalf("the Turn on is stamped %d, the Turn off %d", at, removed.UnixMilli())
	}
}

func writeFileT(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// An unreadable self-registered.json entry may be a Remove. Its app's
// Turn on admits nothing and stays on disk; the start goes on, and the
// entry's bytes are kept.
func TestUnreadableRemoveEntryWithholdsItsAppsTurnOn(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "applications")
	on, _ := json.Marshal(turnOnRecord(10))
	other, _ := json.Marshal(turnOnRecord(10))
	writeFileT(t, filepath.Join(dir, connectionsFile), []byte(`{"agent":`+string(on)+`,"other":`+string(other)+`}`))
	writeFileT(t, filepath.Join(dir, selfRegisteredFile), []byte(`{"agent":{"removing":true,"question":"message-binding:x","unknown_field":1}}`))
	d, err := openApplications(t.Context(), state, "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatalf("the start stopped: %v", err)
	}
	if _, on := d.unconfirmed["agent"]; on {
		t.Fatal("a Turn on admits beside an unreadable entry of its app")
	}
	if m := d.unconfirmed["other"]; m.Agent == nil {
		t.Fatal("another app's Turn on was withheld")
	}
	if d.readConnections(context.Background())["agent"].Mark == nil {
		t.Fatal("the withheld Turn on was deleted")
	}
	kept, _ := os.ReadFile(filepath.Join(dir, selfKeptFile))
	if !bytes.Contains(kept, []byte("unknown_field")) {
		t.Fatalf("the unreadable entry was not kept beside the file: %s", kept)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, selfRegisteredFile)); raw != nil {
		ninetyZeroAccepts(t, raw)
	}
	d2, err := openApplications(t.Context(), state, "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, on := d2.unconfirmed["agent"]; on {
		t.Fatal("the kept entry stopped withholding once it moved beside the file")
	}
}

// A connection record that cannot be read holds as the app's Not now until
// Turn on clears it.
func TestUnreadableNotNowHoldsUntilTurnOn(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "applications")
	writeFileT(t, filepath.Join(dir, connectionsFile), []byte(`{"agent":{"not_now":{"program":7}}}`))
	d, err := openApplications(t.Context(), state, "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, held := d.notNowFor(context.Background(), "agent", ""); !held {
		t.Fatal("an unreadable Not now asks again")
	}
	d.forgetNotNow(context.Background(), "agent", "")
	if _, held := d.notNowFor(context.Background(), "agent", ""); held {
		t.Fatal("Turn on left the unreadable Not now")
	}
}

// A mark whose registration revision is gone stays on disk and admits
// nothing; the next act on its app, here Turn off, clears it.
func TestGoneRevisionMarkStaysInertUntilNextAct(t *testing.T) {
	run := agent1478Fixture(t)
	agent1478Register(t, run, "agent", run.f.answerer.Program)
	if got := run.d.enrollByTurnOn(run.ctx, run.f.panel, "agent", "", placeTurnOn{}, func() error { return nil }); got.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn on: %+v", got)
	}
	m := installMark(run)
	gone := m
	agent := *m.Agent
	gone.Agent = &agent
	gone.RegistrationRevision = strings.Repeat("ef", 24)
	if err := run.d.setConnectionMark(run.ctx, "agent", &gone, nil); err != nil {
		t.Fatal(err)
	}
	if ok, _ := run.d.agentEvidence(gone); ok {
		t.Fatal("a mark of a gone revision admits")
	}
	if run.d.readConnections(run.ctx)["agent"].Mark == nil {
		t.Fatal("the inert mark left the disk before any act")
	}
	if err := run.d.endEnrollmentForProgram(run.ctx, m.Program); err != nil {
		t.Fatal(err)
	}
	if run.d.readConnections(run.ctx)["agent"].Mark != nil {
		t.Fatal("Turn off left the inert mark")
	}
}

// A connected app whose record is damaged reads not connected, asks its one
// question, and after Allow is connected with a readable mark that asks
// nothing more.
func TestDamagedConnectionAsksOnceAndAllowReconnects(t *testing.T) {
	run := agent1478Fixture(t)
	agent1478Register(t, run, "agent", run.f.answerer.Program)
	if got := run.d.enrollByTurnOn(run.ctx, run.f.panel, "agent", "", placeTurnOn{}, func() error { return nil }); got.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn on: %+v", got)
	}
	writeFileT(t, filepath.Join(run.d.dir, connectionsFile), []byte(`{"agent":{"mark":{"kind":"agent","agent":{"basis":"later"}}}}`))
	if _, held := run.d.notNowFor(run.ctx, "agent", ""); held {
		t.Fatal("a damaged mark reads as Not now")
	}
	if got := run.d.currentAgentEnrollment(run.ctx, "agent"); got.Enrollment != nil && got.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
		t.Fatal("a damaged mark reads connected")
	}
	agent1478Set(t, run, "agent", "", true)
	if pending := run.f.a.book.List(true); len(pending) != 1 {
		t.Fatalf("%d questions after the damage", len(pending))
	}
	answer(t, run.f, agent1478Question(t, run, "agent").ID, "keep")
	agent1478Wait(t, run, "agent", "enrolled")
	marks := run.d.viewMarks(run.ctx, readOrNil(t, filepath.Join(run.d.dir, selfRegisteredFile))).marks
	if m := marks["agent"]; m.Agent == nil || m.Agent.State != "enrolled" || m.Agent.basis() != agentBasisQuestion {
		t.Fatalf("after Allow the next start reads %+v", m.Agent)
	}
	if pending := run.f.a.book.List(true); len(pending) != 0 {
		t.Fatalf("%d questions remain after Allow", len(pending))
	}
}

func readOrNil(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return raw
}
