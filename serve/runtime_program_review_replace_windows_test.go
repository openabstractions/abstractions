//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

func TestGroupedProgramReplaceRetainsOwnerAfterStaleMembershipRecheck(t *testing.T) {
	testGroupedProgramReplaceRetainsOwner(t, false, false)
}

func TestGroupedProgramConsecutiveReplacesRetainOwner(t *testing.T) {
	testGroupedProgramReplaceRetainsOwner(t, true, false)
}

func TestGroupedProgramReplaceRetainsOwnerAfterUnclearCommittedPredecessor(t *testing.T) {
	testGroupedProgramReplaceRetainsOwner(t, false, true)
}

func testGroupedProgramReplaceRetainsOwner(t *testing.T, consecutive, firstUnclear bool) {
	t.Helper()
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	run.d.askKeep = nil
	if firstUnclear {
		registration1459Publish(t, run.d, "replace-role-witness", run.f.comfy.Program, "Fixture role", "operator", "")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var candidates []shippedImageReviewCandidate
	for _, name := range []string{"replace-target", "retained-sibling"} {
		data := []byte("inert grouped provider fixture " + name)
		image, err := os.CreateTemp(filepath.Dir(self), "group-owner-*.exe")
		if err != nil {
			t.Fatal(err)
		}
		path := image.Name()
		t.Cleanup(func() { os.Remove(path) })
		if _, err := image.Write(data); err != nil {
			image.Close()
			t.Fatal(err)
		}
		if err := image.Close(); err != nil {
			t.Fatal(err)
		}
		key := identity.NormalizeSubjectProgram(path)
		held, err := openRegistryProgramImage(run.ctx, fileid.Self, key)
		if err != nil {
			t.Fatal(err)
		}
		pin := &applicationV3Source{Program: key, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof}
		held.Close()
		candidate := registry3Candidate(t, name)
		candidate.Key, candidate.Spec.Program = key, key
		candidate.State = registration.StateEnabled
		candidate.IdentityEvidence = registration.IdentityEvidenceProgram
		candidate.Verification, candidate.VerificationReason = registration.VerificationChanged, "identity:changed"
		out := run.d.publishProgramRegistration(run.ctx, "", true, candidate, pin, "fixture-owner")
		if out.Outcome != registration.OutcomeApplied {
			t.Fatal(out)
		}
		candidates = append(candidates, shippedImageReviewCandidate{key, out.Revision, "shipped:unrecorded"})
	}
	reported := make(chan error, 16)
	group := &shippedProgramReview{report: func(err error) { reported <- err }}
	group.snapshot(run.ctx, candidates)
	group.attach(run.k)
	t.Cleanup(group.stop)
	prior := group.question
	if prior == "" || len(group.members) != 2 {
		t.Fatal("fixture needs a previously validated native group", prior, group.members)
	}
	run.d.askKeep = run.k.ask

	key := candidates[0].Key
	var recheckErr error
	siblingOnly := false
	current, _, _, ok := run.d.programReviewRecord(run.ctx, key)
	if !ok {
		t.Fatal("missing replacement target")
	}
	held, digest, err := captureProgramReviewImage(run.ctx, current.Spec.Program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	pin := &applicationV3Source{Program: key, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof, ImageSHA256: digest}
	var next registration.Change
	var intermediate string
	interleaved := false
	run.d.programsChanged = func() {
		if interleaved {
			return
		}
		interleaved = true
		if firstUnclear {
			return
		}
		// The first Replace has committed. Complete the existing worker's
		// stale-member pass before that Replace gets to its Ask.
		recheckErr = group.recheck.Load().RequestAndWait()
		group.mu.Lock()
		siblingOnly = len(group.members) == 1 && group.members[0].record.Key == candidates[1].Key
		group.mu.Unlock()
		if consecutive {
			// Commit and dispatch the next Replace before the first resumes.
			// Its predecessor must be the actual first committed revision.
			candidate, _, _, ok := run.d.programReviewRecord(run.ctx, key)
			if !ok || candidate.Revision == current.Revision {
				t.Fatal("could not read the first committed replacement", candidate)
			}
			intermediate = candidate.Revision
			candidate.Spec.Providers[0].Arguments = []string{"--inert-second-recipe"}
			next = run.d.publishProgramRegistration(run.ctx, intermediate, false, candidate, pin, "fixture-owner")
		}
	}
	current.State = registration.StatePendingApproval
	current.Verification, current.VerificationReason = registration.VerificationUnverified, "identity:unsigned"
	originalWrite, originalRole := run.d.v3.written, run.d.roleDecode
	faultInjected := false
	queuedBefore := group.queued.Load()
	var rechecked chan struct{}
	if firstUnclear {
		rechecked = make(chan struct{}, 1)
		group.recheck.Load().After = func() {
			select {
			case rechecked <- struct{}{}:
			default:
			}
		}
		run.d.mu.Lock()
		run.d.v3.written = func() {
			run.d.v3.written = originalWrite
			if originalWrite != nil {
				originalWrite()
			}
			run.d.roleDecode = func([]byte, string) (bool, error) {
				run.d.roleDecode = originalRole
				faultInjected = true
				return false, errors.New("fixture projection failed after the first Replace index write")
			}
		}
		run.d.mu.Unlock()
	}
	out := run.d.publishProgramRegistration(run.ctx, current.Revision, false, current, pin, "fixture-owner")
	if firstUnclear {
		run.d.mu.Lock()
		run.d.v3.written, run.d.roleDecode = originalWrite, originalRole
		run.d.mu.Unlock()
		if !faultInjected || out.Outcome != registration.OutcomeUnavailable || out.Reason != "persistence" {
			t.Fatal("fixture did not return an unclear first Replace after its index write", out, faultInjected)
		}
		reopened := registration1459Directory(t, filepath.Dir(run.d.dir))
		reading, found := reopened.programReviewReading(run.ctx, key)
		if !found || reading.record.Revision == current.Revision || reading.record.State != registration.StatePendingApproval ||
			reading.source != *pin || reading.approval.KeptGeneration != "" {
			t.Fatal("the reported unavailable Replace did not leave a distinct durable pending revision", reading)
		}
		if interleaved {
			t.Fatal("the unclear Replace invoked the ordinary registry wake")
		}
		if group.queued.Load() == queuedBefore {
			t.Fatal("the committed but unclear Replace did not enqueue the grouped review recheck")
		}
		select {
		case <-rechecked:
		case <-testWait(t):
			t.Fatal("the grouped review did not recheck the committed but unclear Replace")
		}
		group.mu.Lock()
		siblingOnly = group.question != "" && group.question != prior && len(group.members) == 1 && group.members[0].record.Key == candidates[1].Key
		group.mu.Unlock()
		if record, found, err := run.f.a.book.ApplicationRecord(prior); err != nil || found || !siblingOnly {
			t.Fatal("the grouped recheck did not withdraw the old question and retain its sibling", record, found, err, siblingOnly)
		}
		candidate := reading.record
		candidate.Spec.Providers[0].Arguments = []string{"--inert-recipe-after-unclear-write"}
		out = run.d.publishProgramRegistration(run.ctx, reading.record.Revision, false, candidate, pin, "fixture-owner")
		if out.Outcome != registration.OutcomeApplied || out.Revision == reading.record.Revision {
			t.Fatal("the next exact conditional Replace did not commit", out)
		}
	} else if out.Outcome != registration.OutcomeApplied || recheckErr != nil || !siblingOnly {
		t.Fatal("fixture did not interleave Replace and the existing recheck", out, recheckErr, siblingOnly)
	}
	if consecutive {
		if next.Outcome != registration.OutcomeApplied || intermediate != out.Revision || next.Revision == out.Revision {
			t.Fatal("fixture did not commit two successive revisions", out, next, intermediate)
		}
		out = next
	}

	row, _, mark, found := run.d.programSelfEntry(key)
	if !found || row.Revision != out.Revision || row.State != registration.StatePendingApproval || mark.Question != "" {
		t.Fatal("the grouped replacement admitted a parallel one-program question", row, mark)
	}
	pending := run.f.a.book.List(true)
	if len(pending) != 1 || pending[0].Key != asks.ProgramReviewKey || pending[0].ID == prior {
		t.Fatal("expected one new native grouped question", pending)
	}
	facts, err := asks.ProgramReviewFactsFromSlots(pending[0].Content.Slots)
	if err != nil || len(facts.Targets) != 2 {
		t.Fatal("new group lost its still eligible target", facts, err)
	}
	for _, fact := range facts.Targets {
		if fact.Program == key && fact.Revision == out.Revision && fact.FileKey == pin.FileKey && fact.Image == digest {
			if record, found, err := run.f.a.book.ApplicationRecord(prior); err != nil || found {
				t.Fatal("superseded group still exists", record, found, err)
			}
			return
		}
	}
	t.Fatal("new group did not capture the current replacement")
}
