package main

import (
	"bytes"
	"encoding/json"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
)

func captureStandardLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	defer func() { log.SetOutput(previous); log.SetFlags(flags) }()
	// A runtime an earlier test started may have replaced the slog default,
	// which then no longer writes through the log package; both write to buf
	// while fn runs.
	previousSlog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(previousSlog)
	fn()
	return buf.String()
}

func TestEnrollmentPlacesSeedMissingDamagedAndRemoval(t *testing.T) {
	run := agent1478Fixture(t)
	const name = "native-agent"
	agent1478Register(t, run, name, run.f.answerer.Program)
	pending := agent1478Set(t, run, name, "", true)
	answer(t, run.f, agent1478Question(t, run, name).ID, "keep")
	agent1478Wait(t, run, name, "enrolled")

	places, err := enrollmentPlacesForTests(run.d.dir)
	if err != nil || len(places) != 1 {
		t.Fatalf("first Keep did not record the app place: %v %v", places, err)
	}
	place := places[0]
	if place.Name != name || place.Account != run.f.answerer.Account ||
		!identity.SameSubjectProgram(place.Program, run.f.answerer.Program) ||
		place.Identity != pending.Revision || place.KeptMs <= 0 {
		t.Fatalf("first Keep place = %+v", place)
	}
	if got := run.d.unconfirmed[name].agentEnrollmentIdentity(); got != place.Identity {
		t.Fatalf("mark identity %s, place identity %s", got, place.Identity)
	}

	path := enrollmentPlacesPath(run.d.dir)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	output := captureStandardLog(t, func() { run.start(t) })
	if count := strings.Count(output, "applications: enrollment places rebuilt from current enrollments (missing)"); count != 1 {
		t.Fatalf("missing file log lines = %d: %q", count, output)
	}
	if places, err = enrollmentPlacesForTests(run.d.dir); err != nil || len(places) != 1 || places[0] != place {
		t.Fatalf("missing file seed = %+v, %v", places, err)
	}

	if err := os.WriteFile(path, []byte("{damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	output = captureStandardLog(t, func() { run.start(t) })
	if count := strings.Count(output, "applications: enrollment places rebuilt from current enrollments (damaged)"); count != 1 {
		t.Fatalf("damaged file log lines = %d: %q", count, output)
	}
	if places, err = enrollmentPlacesForTests(run.d.dir); err != nil || len(places) != 1 || places[0] != place {
		t.Fatalf("damaged file rebuild = %+v, %v", places, err)
	}

	agent1478Attach(t, run)
	if err := run.d.endEnrollmentForProgram(run.ctx, run.f.answerer.Program); err != nil {
		t.Fatalf("end enrollment = %v", err)
	}
	if read := run.d.readAgentEnrollment(run.ctx, run.f.panel, name); read.Enrollment == nil || read.Enrollment.State != applications.AgentEnrollmentStateNone {
		t.Fatalf("Don't allow left the enrollment: %+v", read)
	}
	if places, err = enrollmentPlacesForTests(run.d.dir); err != nil || len(places) != 0 {
		t.Fatalf("ending enrollment left places = %+v, %v", places, err)
	}
	if got := run.d.remove(run.ctx, run.f.panel, name); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("remove = %+v", got)
	}
}

func TestEnrollmentPlaceOlderThanRemovalRecordIsVoid(t *testing.T) {
	run := agent1478Fixture(t)
	dir := run.d.dir
	old := enrollmentPlace{Name: "native-agent", Account: run.f.answerer.Account,
		Program:  identity.NormalizeSubjectProgram(run.f.answerer.Program),
		Identity: strings.Repeat("11", 24), KeptMs: 100}
	raw, err := encodeEnrollmentPlaces([]enrollmentPlace{old})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(enrollmentPlacesPath(dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	removedDir := filepath.Join(filepath.Dir(dir), "applications-v3")
	if err := os.MkdirAll(removedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	removals, err := json.Marshal(applicationRemovals{Removals: []applicationRemoval{{Application: old.Name,
		Revision: strings.Repeat("22", 24), RemovedAt: time.UnixMilli(200).UTC()}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(removedDir, applicationRemovalsFile), removals, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, found, err := run.d.enrollmentPlaceFor(run.ctx, old.Name, old.Account, old.Program); err != nil || found {
		t.Fatalf("older row was not void: found=%v err=%v", found, err)
	}
	if !run.d.lock(run.ctx) {
		t.Fatal("lock")
	}
	next, err := run.d.rememberEnrollmentPlaceLocked(run.ctx, old.Name, old.Account, old.Program, strings.Repeat("33", 24), 300, nil)
	run.d.unlock()
	if err != nil || next.Identity != strings.Repeat("33", 24) || next.KeptMs != 300 {
		t.Fatalf("new Keep after removal = %+v, %v", next, err)
	}
}

func TestRefusalEndsDisconnectedPlace(t *testing.T) {
	run := agent1478Fixture(t)
	const name = "native-agent"
	program := run.f.answerer.Program
	agent1478Register(t, run, name, program)
	agent1478Set(t, run, name, "", true)
	answer(t, run.f, agent1478Question(t, run, name).ID, "keep")
	agent1478Wait(t, run, name, "enrolled")
	read := run.d.readAgentEnrollment(run.ctx, run.f.panel, name)
	agent1478Set(t, run, name, read.Enrollment.Revision, false)
	if places, err := enrollmentPlacesForTests(run.d.dir); err != nil || len(places) != 1 {
		t.Fatal(places, err)
	}
	if err := run.d.endEnrollmentForProgram(run.ctx, program); err != nil {
		t.Fatal(err)
	}
	run.start(t)
	if places, err := enrollmentPlacesForTests(run.d.dir); err != nil || len(places) != 0 {
		t.Fatal(places, err)
	}
}

func TestPlaceRejectsUncertainRemovalHistory(t *testing.T) {
	run := agent1478Fixture(t)
	d := run.d
	p := enrollmentPlace{Name: "native-agent", Account: d.owner, Program: identity.NormalizeSubjectProgram(run.f.answerer.Program), Identity: strings.Repeat("11", 24), KeptMs: 100}
	if !enrollmentPlaceVoid(p, map[string]int64{p.Name: p.KeptMs}) {
		t.Fatal("ambiguous timestamp")
	}
	raw, err := encodeEnrollmentPlaces([]enrollmentPlace{p})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(enrollmentPlacesPath(d.dir), raw, 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(filepath.Dir(d.dir), "applications-v3")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, applicationRemovalsFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	logged := captureStandardLog(t, func() {
		if _, found, err := d.enrollmentPlaceFor(run.ctx, p.Name, p.Account, p.Program); found || err != nil {
			t.Fatal(found, err)
		}
	})
	if strings.Count(logged, "removal history could not be read") != 1 {
		t.Fatal(logged)
	}
	d.seedEnrollmentPlacesAtOpen()
	if places, err := enrollmentPlacesForTests(d.dir); err != nil || len(places) != 0 {
		t.Fatal(places, err)
	}
}

func TestCurrentMarkRepairsConflictingPlace(t *testing.T) {
	run := agent1478Fixture(t)
	const name = "native-agent"
	agent1478Register(t, run, name, run.f.answerer.Program)
	agent1478Set(t, run, name, "", true)
	answer(t, run.f, agent1478Question(t, run, name).ID, "keep")
	agent1478Wait(t, run, name, "enrolled")
	rows, err := enrollmentPlacesForTests(run.d.dir)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	original := rows[0]
	rows[0].Identity = strings.Repeat("ee", 24)
	raw, err := encodeEnrollmentPlaces(rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, restart := range []bool{false, true} {
		if err := os.WriteFile(enrollmentPlacesPath(run.d.dir), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if restart {
			run.start(t)
		} else {
			run.d.mu.Lock()
			got, err := run.d.storeEnrollmentPlaceLocked(run.ctx, name, original.Account, original.Program, original.Identity, original.KeptMs, true, nil)
			run.d.mu.Unlock()
			if err != nil || got != original {
				t.Fatal(got, err)
			}
		}
		if after, err := enrollmentPlacesForTests(run.d.dir); err != nil || len(after) != 1 || after[0] != original {
			t.Fatal(after, err)
		}
	}
}

// Rows read with and without the held fields: absent reads as an app that
// is on, a held row keeps its install, and an install without a Turn off
// time, a negative time or an oversized install refuses the file.
func TestEnrollmentPlacesDecodeHeldFields(t *testing.T) {
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "agent.exe"))
	row := func(extra string) string {
		return `{"name":"agent","account":"S-1-5-21-1","program":` + string(mustJSON(t, program)) + `,"identity":"` + strings.Repeat("ab", 24) + `","kept_ms":100` + extra + `}`
	}
	file := func(rows ...string) []byte {
		return []byte(`{"profile":"enrollment-places@1","places":[` + strings.Join(rows, ",") + `]}`)
	}
	on, err := decodeEnrollmentPlaces(file(row("")))
	if err != nil || len(on) != 1 || on[0].held() || on[0].TurnedOffMs != 0 || on[0].Install != "" {
		t.Fatalf("a row without the held fields: %+v %v", on, err)
	}
	held, err := decodeEnrollmentPlaces(file(row(`,"turned_off_ms":200,"install":"install-1"`)))
	if err != nil || len(held) != 1 || !held[0].held() || held[0].TurnedOffMs != 200 || held[0].Install != "install-1" {
		t.Fatalf("a held row: %+v %v", held, err)
	}
	raw, err := encodeEnrollmentPlaces(held)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := decodeEnrollmentPlaces(raw); err != nil || again[0] != held[0] {
		t.Fatalf("a held row did not survive its own encoding: %+v %v", again, err)
	}
	if raw, _ := encodeEnrollmentPlaces(on); bytes.Contains(raw, []byte("turned_off_ms")) || bytes.Contains(raw, []byte(`"install"`)) {
		t.Fatalf("a row that is on wrote the held fields: %s", raw)
	}
	for _, bad := range []string{`,"install":"install-1"`, `,"turned_off_ms":-1`, `,"turned_off_ms":200,"install":"` + strings.Repeat("x", 257) + `"`} {
		if _, err := decodeEnrollmentPlaces(file(row(bad))); err == nil {
			t.Errorf("row %s was accepted", bad)
		}
	}
	removed := map[string]int64{"agent": 200}
	if enrollmentPlaceVoid(held[0], removed) {
		t.Error("a held row is void by its own Turn off record")
	}
	if !enrollmentPlaceVoid(held[0], map[string]int64{"agent": 201}) || !enrollmentPlaceVoid(held[0], nil) {
		t.Error("a held row outlived a later removal or an unreadable history")
	}
	if !enrollmentPlaceVoid(on[0], removed) {
		t.Error("a row that is on outlived a later removal")
	}
}
