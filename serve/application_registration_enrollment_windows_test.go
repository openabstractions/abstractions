//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
)

// An enrollment writes the registration enrollment beside its self mark,
// with the same identity, and admission reads either: with the self mark
// gone, the registration enrollment admits the same process.
func TestRegistrationEnrollmentIsWrittenAndAdmits(t *testing.T) {
	r := agentAdmissionMemoFixture(t, "", time.Hour)
	d := r.run.d
	d.mu.Lock()
	mark := d.unconfirmed["native-agent"]
	d.mu.Unlock()
	enrolled, _ := d.readRegistrationEnrollments(r.run.ctx)
	e, ok := enrolled["native-agent"]
	if !ok || e.Identity != mark.agentEnrollmentIdentity() || e.ProgramKey != mark.ProgramKey || e.Question != mark.Question {
		t.Fatalf("registration enrollment %+v for mark %+v", e, mark)
	}
	if ok, _ := r.admit(t, r.call); !ok {
		t.Fatal("the enrolled process was refused")
	}
	path := filepath.Join(d.dir, selfRegisteredFile)
	if err := cas.ChangeLimitContext(r.run.ctx, path, d.store.MaxBytes, func(current []byte) ([]byte, error) {
		marks := map[string]selfMark{}
		if err := json.Unmarshal(current, &marks); err != nil {
			return nil, err
		}
		delete(marks, "native-agent")
		return json.Marshal(marks)
	}); err != nil {
		t.Fatal(err)
	}
	d.agentAdmissionChangedElsewhere()
	if ok, full := r.admit(t, r.call); !ok || full != 1 {
		t.Fatal("the registration enrollment did not admit", ok, full)
	}
}

// Admission reads the registration enrollments only: without them an
// enrolled self mark admits nothing, and the projection the runtime writes
// at open, from the self marks an earlier runtime left, admits it again.
func TestAdmissionReadsTheRegistrationEnrollmentOnly(t *testing.T) {
	r := agentAdmissionMemoFixture(t, "", time.Hour)
	d := r.run.d
	if ok, _ := r.admit(t, r.call); !ok {
		t.Fatal("the enrolled process was refused")
	}
	if err := os.Remove(filepath.Join(d.dir, registrationEnrollmentFile)); err != nil {
		t.Fatal(err)
	}
	d.agentAdmissionChangedElsewhere()
	if ok, _ := r.admit(t, r.call); ok {
		t.Fatal("a self mark alone admitted")
	}
	d.mu.Lock()
	marks := maps.Clone(d.unconfirmed)
	d.mu.Unlock()
	d.writeRegistrationEnrollments(r.run.ctx, marks)
	d.agentAdmissionChangedElsewhere()
	if ok, _ := r.admit(t, r.call); !ok {
		t.Fatal("the projected registration enrollment did not admit")
	}
}

// A revoke narrows the registration enrollments before it writes the self
// marks: when the write after them fails, the revoked enrollment still
// admits nothing.
func TestRevokeRefusesWhenTheEnrollmentWriteFails(t *testing.T) {
	r := agentAdmissionMemoFixture(t, "", time.Hour)
	if ok, _ := r.admit(t, r.call); !ok {
		t.Fatal("the enrolled process was refused")
	}
	failed := errors.New("enrollment write failed")
	prior := registrationEnrollmentChange
	registrationEnrollmentChange = func(context.Context, string, int64, func([]byte) ([]byte, error)) error { return failed }
	t.Cleanup(func() { registrationEnrollmentChange = prior })
	agent1478Set(t, r.run, "native-agent", r.revision, false)
	if ok, _ := r.admit(t, r.call); ok {
		t.Fatal("a revoked enrollment admitted after the enrollment write failed")
	}
}

// Writing the same registration enrollments again, as each start does,
// publishes nothing; a change of their content publishes once.
func TestOnlyAnEnrollmentChangeWakesParkedChats(t *testing.T) {
	r := agentAdmissionMemoFixture(t, "", time.Hour)
	d := r.run.d
	wakes := 0
	wake := func() { wakes++ }
	d.enrollmentsChanged.Store(&wake)
	t.Cleanup(func() { d.enrollmentsChanged.Store(nil) })
	d.mu.Lock()
	marks := maps.Clone(d.unconfirmed)
	d.mu.Unlock()
	d.writeRegistrationEnrollments(r.run.ctx, marks)
	d.repairRegistrationEnrollments(r.run.ctx)
	if wakes != 0 {
		t.Fatalf("equal enrollments woke parked chats %d times", wakes)
	}
	narrowed := maps.Clone(marks)
	delete(narrowed, "native-agent")
	d.writeRegistrationEnrollments(r.run.ctx, narrowed)
	if wakes != 1 {
		t.Fatalf("a changed enrollment woke parked chats %d times, want 1", wakes)
	}
	d.writeRegistrationEnrollments(r.run.ctx, narrowed)
	if wakes != 1 {
		t.Fatalf("a repeated write woke parked chats again: %d", wakes)
	}
}

// Enrollments that do not read are an error, never none: admission answers
// with that error and no app reads as not turned on, while a missing record
// still reads as none.
func TestUnreadableEnrollmentsAreNeverNone(t *testing.T) {
	r := agentAdmissionMemoFixture(t, "", time.Hour)
	d := r.run.d
	if ok, _ := r.admit(t, r.call); !ok {
		t.Fatal("the enrolled process was refused")
	}
	path := filepath.Join(d.dir, registrationEnrollmentFile)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if enrolled, err := d.readRegistrationEnrollments(r.run.ctx); err != nil || len(enrolled) != 0 {
		t.Fatalf("a missing record read as %v, %v", enrolled, err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := d.readRegistrationEnrollments(r.run.ctx); err == nil {
		t.Fatal("a folder in place of the enrollments read as a record")
	}
	d.agentAdmissionChangedElsewhere()
	p, err := r.call.Peer()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.captureApplicationAgent(r.run.ctx, p, "native-agent"); ok || err == nil {
		t.Fatalf("admission answered %v, %v; want an error", ok, err)
	}
}
