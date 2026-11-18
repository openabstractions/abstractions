package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// A program registration another program makes asks nothing: it waits pending
// until the person reviews it in the Panel (VISION 2026-10-06, amended
// 2026-11-10). The Panel's review, an operator's Replace, asks the person to
// keep it.
func TestRegistryV3RegistrationAsksOnlyOnAnOperatorsAction(t *testing.T) {
	t.Run("outside", func(t *testing.T) { testRegistryV3UnchangedPanelReview(t, false, false) })
	t.Run("contained", func(t *testing.T) { testRegistryV3UnchangedPanelReview(t, true, false) })
	t.Run("persisted contained group", func(t *testing.T) { testRegistryV3UnchangedPanelReview(t, true, true) })
}

func testRegistryV3UnchangedPanelReview(t *testing.T, contained, grouped bool) {
	t.Helper()
	r, run, caller, program := registry3UnsignedPersonFixture(t)
	if contained {
		program = registryReviewContainedFixture(t)
	}
	held, err := openRegistryProgramImage(run.ctx, fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	_, containmentErr := registryHeldImageToolsRelative(run.ctx, held)
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if (containmentErr == nil) != contained {
		t.Fatalf("fixture containment = %v, want %v", containmentErr, contained)
	}
	rights := r.operator.credentials.runtimeRights
	saved := rights.operators
	defer func() { rights.operators = saved }()
	rights.operators = nil
	record := registry3RegisterUnsigned(t, r, run, caller, program)
	_, pinned, mark, ok := run.d.programSelfEntry(record.Key)
	if !ok || mark.Question != "" || pinned.ImageSHA256 == "" {
		t.Fatal("another program's registration asked", ok, mark)
	}
	assertUnasked := func() {
		t.Helper()
		if _, _, mark, ok := run.d.programSelfEntry(record.Key); !ok || mark.Question != "" {
			t.Fatal("the pending registration changed or asked", ok, mark)
		}
		questions, _, err := run.f.a.book.ApplicationHistory()
		if err != nil || len(questions) != 0 {
			t.Fatal("a rejected Review left a question", questions, err)
		}
	}
	run.k.resume()
	assertUnasked()

	peer, _ := applicationV3NativePeer(t)
	panelSubject, err := enforce.SubjectFromPeer(peer)
	if err != nil || panelSubject.Account != rights.owner {
		t.Fatal("the native caller was not bound to the fixture account", panelSubject, err)
	}
	if err := rights.policy.Set(panelSubject, ActionProviderManage, "account", true); err != nil {
		t.Fatal(err)
	}
	rights.operators = []string{panelSubject.Program}
	review := func(revision string) registration.Change {
		caller := inference.Subject{Account: panelSubject.Account, Program: panelSubject.Program}
		return r.registerProgram(run.ctx, caller, revision, false, record.Spec, peer)
	}
	if out := review(record.Revision); out.Outcome != registration.OutcomeForbidden || out.Reason != "approval:panel_review" {
		t.Fatal("unchanged Review without Panel proof", out)
	}
	assertUnasked()
	panelPath, err := peer.Path.AtLeast(listen.Program.Path)
	if err != nil {
		t.Fatal(err)
	}
	panel, err := openPanelImage(run.ctx, peer, panelPath, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	rights.panels = panelRoster{images: []fileid.Handle{panel}, imagePaths: []string{panelPath}}
	t.Cleanup(rights.close)
	if !rights.isPanelPeer(run.ctx, peer) {
		t.Fatal("fixture did not authenticate the Panel")
	}
	if out := review("stale-revision"); out.Outcome != registration.OutcomeConflict || out.Reason != "revision" {
		t.Fatal("stale native Review", out)
	}
	assertUnasked()
	if grouped {
		assertGroupedReviewOwnsPendingProgram(t, run, record, pinned, review)
		return
	}
	keep := run.d.askKeepForReview
	run.d.askKeepForReview = nil
	if out := review(record.Revision); out.Outcome != registration.OutcomeUnavailable || out.Reason != "approval:unavailable" {
		t.Fatal("Review without its question keeper", out)
	}
	run.d.askKeepForReview = keep
	assertUnasked()

	setVerification := func(verification registration.Verification, reason string) {
		t.Helper()
		out := run.d.editProgramRegistration(run.ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
			current := s.programs[record.Key]
			current.Verification, current.VerificationReason = verification, reason
			s.programs[record.Key] = current
			return registration.Change{Outcome: registration.OutcomeApplied, Revision: current.Revision}, nil
		})
		if out.Outcome != registration.OutcomeApplied || out.Revision != record.Revision {
			t.Fatal("fixture changed the Review revision", out)
		}
	}
	run.d.askKeepForReview = func(ctx context.Context, target programReviewQuestion) error {
		setVerification(registration.VerificationChanged, "identity:changed")
		return keep(ctx, target)
	}
	if out := review(record.Revision); out.Outcome != registration.OutcomeUnavailable || out.Reason != "approval:unavailable" {
		t.Fatal("Review with displaced verification at the same revision", out)
	}
	assertUnasked()
	run.d.askKeepForReview = keep
	setVerification(record.Verification, record.VerificationReason)

	out := review(record.Revision)
	if out.Outcome != registration.OutcomeApplied || out.Reason != "approval:pending" || out.Revision != record.Revision {
		t.Fatal("the authenticated Panel's unchanged Review", out)
	}
	question := programKeepQuestion(t, run, record.Key)
	if out := review(record.Revision); out.Outcome != registration.OutcomeApplied || out.Revision != record.Revision {
		t.Fatal("replayed Review", out)
	}
	got, source, mark, ok := run.d.programSelfEntry(record.Key)
	if !ok || got.Revision != record.Revision || got.Epoch != record.Epoch || !reflect.DeepEqual(got.Spec, record.Spec) ||
		got.State != registration.StatePendingApproval || source != pinned || mark.Question != question.ID {
		t.Fatalf("Review changed the pinned program or question: %+v %+v %+v", got, source, mark)
	}
	questions, _, err := run.f.a.book.ApplicationHistory()
	if err != nil || len(questions) != 1 || questions[0].ID != question.ID || questions[0].Key != asks.SelfRegisteredNoRequestsKey || !questions[0].Pending() {
		t.Fatal("the exact Review must own one pending question", questions, err)
	}
}

func assertGroupedReviewOwnsPendingProgram(t *testing.T, run *selfRegisteredRun, record registration.Registration, pinned applicationV3Source, review func(string) registration.Change) {
	t.Helper()
	target := programReviewQuestion{
		key: record.Key, revision: record.Revision, image: pinned,
		verification: record.Verification, verificationReason: record.VerificationReason,
	}
	if run.k.programReview != nil || !run.d.ordinaryProgramReviewCurrent(run.ctx, target) {
		t.Fatal("fixture needs a current ordinary candidate before the grouped owner starts")
	}
	group := &shippedProgramReview{d: run.d}
	member, found := group.captureReviewMember(run.ctx, shippedImageReviewCandidate{record.Key, record.Revision, "approval:pending"})
	if !found || !member.fact.Supported {
		t.Fatal("fixture could not capture the contained grouped member", member)
	}
	slots, err := asks.ProgramReviewSlots(asks.ProgramReviewFacts{Targets: []asks.ProgramReviewTarget{member.fact}})
	if err != nil {
		t.Fatal(err)
	}
	question, outcome, err := run.f.a.book.AskApplication(run.f.a.scope, run.f.a.display, "fixture-native-group", asks.ProgramReviewKey, slots, listen.Seen{})
	if err != nil || outcome != "pending" {
		t.Fatal("grouped question admission", outcome, err)
	}
	if err := run.d.markProgramReview(run.ctx, []programReviewMember{member}, question.ID, func() {}); err != nil {
		t.Fatal(err)
	}
	if out := review(record.Revision); out.Outcome != registration.OutcomeUnavailable || out.Reason != "approval:unavailable" {
		t.Fatal("persisted group did not prevent an ordinary Review", out)
	}
	// The ordinary snapshot was captured before the grouped marker. Its
	// marker CAS must also refuse after the group takes ownership.
	if run.d.setProgramQuestionForReview(run.ctx, record.Key, pinned.Program, "fixture-displaced-ordinary", record.Revision, &target) {
		t.Fatal("ordinary marker displaced the persisted grouped Review")
	}
	reading, ok := run.d.programReviewReading(run.ctx, record.Key)
	if !ok || reading.approval.Review != member.reviewMark(question.ID) || reading.approval.Question != "" {
		t.Fatal("grouped Review marker changed", reading.approval)
	}
	questions, _, err := run.f.a.book.ApplicationHistory()
	if err != nil || len(questions) != 1 || questions[0].ID != question.ID || questions[0].Key != asks.ProgramReviewKey || !questions[0].Pending() {
		t.Fatal("one persisted grouped question must remain", questions, err)
	}
}

func registryReviewContainedFixture(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(filepath.Dir(self), "oa-unchanged-review-*.exe")
	if err != nil {
		t.Fatal(err)
	}
	program := file.Name()
	t.Cleanup(func() { _ = os.Remove(program) })
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	return program
}
