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
	e, ok := d.readRegistrationEnrollments(r.run.ctx)["native-agent"]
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
