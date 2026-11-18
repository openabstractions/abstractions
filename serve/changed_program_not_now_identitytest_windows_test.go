//go:build oa_identitytest && windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// notNowRules gives the connected app a permit beyond its declaration and a
// Never, and returns how the app's path decides an action.
func (u *personFolderUpdate) notNowRules(t *testing.T) (extra, never string, decide func(string) rwire.DecisionOutcome) {
	t.Helper()
	r := u.run.f.a.rights
	extra, never = "abstraction.test/extra", "abstraction.test/never"
	for _, action := range []string{extra, never} {
		if err := r.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	rules := []rwire.PolicyRule{
		{Subject: u.subject, Action: extra, Resource: "account", Permit: true},
		{Subject: u.subject, Action: never, Resource: "account", Permit: false},
	}
	if _, err := r.policy.EnsureRules(t.Context(), rules, rights.RuleEdit{By: r.self(), Why: "asked at first use"}, t.Context().Err); err != nil {
		t.Fatal(err)
	}
	decide = func(action string) rwire.DecisionOutcome { return storedOutcome(r, u.subject, action, "account") }
	return extra, never, decide
}

// storedOutcome is how the saved rule for one target reads, whatever image
// the program has now: permitted for a permit, denied for a Block or Never.
func storedOutcome(r *runtimeRights, subject rwire.Subject, action, resource string) rwire.DecisionOutcome {
	read := r.policy.ReadRule(subject, action, resource)
	switch {
	case read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil:
		return rwire.DecisionOutcomeNotGranted
	case read.Record.Rule.Permit:
		return rwire.DecisionOutcomePermitted
	default:
		return rwire.DecisionOutcomeDenied
	}
}

// keptRules fails unless the app's path still decides as the person left it.
func keptRules(t *testing.T, when, extra, never string, decide func(string) rwire.DecisionOutcome) {
	t.Helper()
	if got := decide(extra); got != rwire.DecisionOutcomePermitted {
		t.Fatalf("%s: the extra permit decides %v", when, got)
	}
	if got := decide(never); got != rwire.DecisionOutcomeDenied {
		t.Fatalf("%s: the Never decides %v", when, got)
	}
	if got := decide(grants.NotificationPostAction); got != rwire.DecisionOutcomePermitted {
		t.Fatalf("%s: the declared permit decides %v", when, got)
	}
}

// askChanged raises the changed-program question about to and returns its id.
func (u *personFolderUpdate) askChanged(t *testing.T, from, to string) string {
	t.Helper()
	a := u.run.f.a
	if !a.askChangedProgram(u.run.ctx, u.subject, buildSHA(u.builds[from]), rights.AppImage{Digest: buildSHA(u.builds[to])}) {
		t.Fatal("the changed program question was not raised")
	}
	id := a.changedProgramQuestion(u.program)
	if id == "" {
		t.Fatal("no open changed program question")
	}
	return id
}

// settled waits until the runtime finished with the answer to question id.
func (u *personFolderUpdate) settled(t *testing.T, id string) {
	t.Helper()
	a := u.run.f.a
	deadline := testWaitDeadline(t)
	for {
		a.changedMu.Lock()
		_, tracked := a.changedReviews[id]
		a.changedMu.Unlock()
		if !tracked {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the runtime did not finish with the answer")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// markOn reports whether the app's enrollment mark is enrolled and names
// tag's image where it records one.
func (u *personFolderUpdate) markOn(t *testing.T, tag string) bool {
	t.Helper()
	d, ctx := u.run.d, u.run.ctx
	if !d.lock(ctx) {
		t.Fatal(ctx.Err())
	}
	defer d.unlock()
	ok := false
	if err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		m := marks[fixturePanelApp]
		ok = m.Agent != nil && m.Agent.State == "enrolled" && (m.Agent.ImageHash == "" || strings.EqualFold(m.Agent.ImageHash, buildSHA(u.builds[tag])))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return ok
}

func (u *personFolderUpdate) pinnedTo(t *testing.T, tag string) bool {
	t.Helper()
	pinned, err := u.run.d.programPinImage(u.run.ctx, u.program)
	if err != nil {
		t.Fatal(err)
	}
	return pinned == buildSHA(u.builds[tag])
}

// Not now on a changed program writes nothing: the pin, every permit and
// Block and the connection stay. The question waits the ordinary pause and
// the next ask's Allow brings everything to the new image unchanged.
func TestNotNowKeepsAChangedProgramsPermissions(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	a := u.run.f.a
	extra, never, decide := u.notNowRules(t)
	u.place(t, "n1")
	id := u.askChanged(t, "n", "n1")
	if _, outcome, err := a.book.AnswerApplication(id, "not_now"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	u.settled(t, id)
	if !u.pinnedTo(t, "n") {
		t.Fatal("Not now moved the pin")
	}
	keptRules(t, "after Not now", extra, never, decide)
	if !u.markOn(t, "n") || !strings.EqualFold(u.connectRecordImage(t), buildSHA(u.builds["n"])) {
		t.Fatal("Not now moved the app's connection off the old image")
	}
	if u.markAtCurrentImage(t) {
		t.Fatal("Not now enrolled the new image")
	}
	if !a.askChangedProgram(u.run.ctx, u.subject, buildSHA(u.builds["n"]), rights.AppImage{Digest: buildSHA(u.builds["n1"])}) || u.questions() != 0 {
		t.Fatal("the question came back before the pause ended")
	}
	saved := firstUseRefuseInterval
	firstUseRefuseInterval = 0
	t.Cleanup(func() { firstUseRefuseInterval = saved })
	again := u.askChanged(t, "n", "n1")
	if again == id {
		t.Fatal("the next ask reused the answered question")
	}
	if _, outcome, err := a.book.AnswerApplication(again, "keep"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	deadline := testWaitDeadline(t)
	for !u.markAtCurrentImage(t) {
		if time.Now().After(deadline) {
			t.Fatal("after Allow the enrollment mark does not name the changed image")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !u.pinnedTo(t, "n1") {
		t.Fatal("Allow did not move the pin")
	}
	keptRules(t, "after Allow", extra, never, decide)
}

// A changed-program question that expires writes nothing, and the next need
// asks again.
func TestExpiredChangedProgramQuestionAsksAgain(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	a := u.run.f.a
	extra, never, decide := u.notNowRules(t)
	u.place(t, "n1")
	if err := a.book.SetKeyLifetime(asks.ProgramReviewKey, time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	if !a.askChangedProgram(u.run.ctx, u.subject, buildSHA(u.builds["n"]), rights.AppImage{Digest: buildSHA(u.builds["n1"])}) {
		t.Fatal("the changed program question was not raised")
	}
	deadline := testWaitDeadline(t)
	for {
		a.changedMu.Lock()
		n := len(a.changedReviews)
		a.changedMu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the expired question is still followed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !u.pinnedTo(t, "n") {
		t.Fatal("the expired question moved the pin")
	}
	keptRules(t, "after the question expired", extra, never, decide)
	if !u.markOn(t, "n") || u.markAtCurrentImage(t) || !strings.EqualFold(u.connectRecordImage(t), buildSHA(u.builds["n"])) {
		t.Fatal("the expired question changed the app's connection")
	}
	if err := a.book.SetKeyLifetime(asks.ProgramReviewKey, asks.DefaultPendingLifetime); err != nil {
		t.Fatal(err)
	}
	if !a.askChangedProgram(u.run.ctx, u.subject, buildSHA(u.builds["n"]), rights.AppImage{Digest: buildSHA(u.builds["n1"])}) || u.questions() != 1 {
		t.Fatalf("the next need after the expiry asked %d questions", u.questions())
	}
}

// Turn on or Connect in the Panel while a changed-program question stands,
// open or answered Not now, is that question's Allow: a permit beyond the
// declaration survives and the question closes.
func TestPanelConnectWhileChangedProgramWaitsIsAllow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer string
	}{{"open", ""}, {"not_now", "not_now"}} {
		t.Run(tc.name, func(t *testing.T) {
			u := newPersonFolderUpdate(t, map[string]identity.Code{})
			a := u.run.f.a
			extra, never, decide := u.notNowRules(t)
			entry := u.place(t, "n1")
			id := u.askChanged(t, "n", "n1")
			if tc.answer != "" {
				if _, outcome, err := a.book.AnswerApplication(id, tc.answer); err != nil || outcome != "answered" {
					t.Fatal(outcome, err)
				}
				u.settled(t, id)
			}
			if got := u.connect(t, entry.Revision); got.Outcome != applications.ConnectOutcomeApplied && got.Outcome != applications.ConnectOutcomeUnchanged {
				t.Fatalf("Connect: %+v", got)
			}
			if !u.pinnedTo(t, "n1") {
				t.Fatal("the Connect did not move the pin to the connected image")
			}
			keptRules(t, "after the Connect", extra, never, decide)
			if !u.markAtCurrentImage(t) {
				t.Fatal("the Connect did not enroll the connected image")
			}
			if open := a.changedProgramQuestion(u.program); open != "" {
				t.Fatalf("the question %s stays open after the Connect", open)
			}
		})
	}
}

// While a changed program waits after Not now, a running process of the
// old image keeps its permits and the new image's process is refused.
func TestOldImageKeepsItsPermitsWhileNewWaits(t *testing.T) {
	r := testRights(t, t.TempDir())
	defer r.close()
	book, err := asks.LoadApplicationBook(filepath.Join(t.TempDir(), "application.json"))
	if err != nil {
		t.Fatal(err)
	}
	a := &runtimeAsks{book: book, rights: r, report: func(err error) { t.Log(err) }, scope: "asks-owner-program@1:runtime", display: "runtime"}
	r.firstUse, r.awaitQuestions, r.pendingQuestions = a.admitFirstUse, a.awaitQuestions, a.pendingQuestions
	a.bindChangedProgram(r)
	exe := testProgram(t)
	self, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	identity.IdentityTestTrust(t, map[string]identity.Code{})
	app := filepath.Join(t.TempDir(), "Apps", "Chat", "Chat.exe")
	first := publisherAppBuild(t, self, "waits-1")
	second := publisherAppBuild(t, self, "waits-2")
	installPublisherApp(t, app, first)
	const action, resource = "abstraction.router/route", "old-image-waits"
	subject := rwire.Subject{Account: r.owner, Program: identity.CanonicalProgramPath(filepath.Clean(app))}
	if err := r.policy.Set(subject, action, resource, true); err != nil {
		t.Fatal(err)
	}
	old, stopOld := connectPublisherApp(t, app)
	defer stopOld()
	if err := r.Require(context.Background(), old, action, resource); err != nil {
		t.Fatalf("first image: %v", err)
	}
	if err := os.Rename(app, app+".old"); err != nil {
		t.Fatal(err)
	}
	installPublisherApp(t, app, second)
	next, stopNext := connectPublisherApp(t, app)
	defer stopNext()
	if err := r.Require(context.Background(), next, action, resource); err == nil {
		t.Fatal("the changed image was permitted without an answer")
	}
	pending := book.List(true)
	if len(pending) != 1 || pending[0].Key != asks.ProgramReviewKey {
		t.Fatalf("changed program question = %+v", pending)
	}
	if _, outcome, err := book.AnswerApplication(pending[0].ID, "not_now"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	deadline := testWaitDeadline(t)
	for {
		a.changedMu.Lock()
		n := len(a.changedReviews)
		a.changedMu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the runtime did not finish with the answer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := r.Require(context.Background(), old, action, resource); err != nil {
		t.Fatalf("the old image's process after Not now: %v", err)
	}
	if err := r.Require(context.Background(), next, action, resource); err == nil {
		t.Fatal("the new image's process was permitted after Not now")
	}
	if pin := r.policy.PinOf(context.Background(), subject); pin.Digest != buildSHA(first) {
		t.Fatalf("Not now moved the pin to %s", pin.Digest)
	}
	if got := storedOutcome(r, subject, action, resource); got != rwire.DecisionOutcomePermitted {
		t.Fatalf("Not now changed the stored permit: %v", got)
	}
	if open := book.List(true); len(open) != 0 {
		t.Fatalf("the new image asked again inside the pause: %+v", open)
	}
}

// A Connect while a changed-program question stands, open or answered Not
// now, moves the app's enrollment to the running image even though every
// permit is the same before and after: the enrollment takes a new revision
// and the Connect answers applied.
func TestConnectMovesTheEnrollmentWhenEveryPermitStays(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer string
	}{{"open", ""}, {"not_now", "not_now"}} {
		t.Run(tc.name, func(t *testing.T) {
			u := newPersonFolderUpdate(t, map[string]identity.Code{})
			a := u.run.f.a
			extra, never, decide := u.notNowRules(t)
			before := u.run.d.currentAgentEnrollment(u.run.ctx, fixturePanelApp)
			if before.Enrollment == nil || before.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
				t.Fatalf("the app is not enrolled before the update: %+v", before)
			}
			entry := u.place(t, "n1")
			id := u.askChanged(t, "n", "n1")
			if tc.answer != "" {
				if _, outcome, err := a.book.AnswerApplication(id, tc.answer); err != nil || outcome != "answered" {
					t.Fatal(outcome, err)
				}
				u.settled(t, id)
			}
			keptRules(t, "before the Connect", extra, never, decide)
			got := u.connect(t, entry.Revision)
			keptRules(t, "after the Connect", extra, never, decide)
			after := u.run.d.currentAgentEnrollment(u.run.ctx, fixturePanelApp)
			if after.Enrollment == nil || after.Enrollment.Revision == before.Enrollment.Revision {
				t.Fatalf("the enrollment stays on revision %s after the Connect (%+v)", before.Enrollment.Revision, got)
			}
			if !u.markAtCurrentImage(t) {
				t.Fatal("the enrollment does not name the running image")
			}
			if got.Outcome != applications.ConnectOutcomeApplied {
				t.Fatalf("the Connect that moved the enrollment answers %+v", got)
			}
		})
	}
}

// A Connect whose Allow could not move the pin answers unavailable and edits
// no rule: the person's extra permit stays, and the next Connect finishes.
func TestConnectWhoseAllowCouldNotMoveThePinDropsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer string
	}{{"open", ""}, {"not_now", "not_now"}} {
		t.Run(tc.name, func(t *testing.T) {
			u := newPersonFolderUpdate(t, map[string]identity.Code{})
			a := u.run.f.a
			extra, never, decide := u.notNowRules(t)
			entry := u.place(t, "n1")
			id := u.askChanged(t, "n", "n1")
			if tc.answer != "" {
				if _, outcome, err := a.book.AnswerApplication(id, tc.answer); err != nil || outcome != "answered" {
					t.Fatal(outcome, err)
				}
				u.settled(t, id)
			}
			failed := false
			changedProgramPinFails = func() error {
				if failed {
					return nil
				}
				failed = true
				return errors.New("the rights file could not be written")
			}
			t.Cleanup(func() { changedProgramPinFails = nil })
			got := u.connect(t, entry.Revision)
			if !failed || got.Outcome != applications.ConnectOutcomeUnavailable || got.Reason != "image" {
				t.Fatalf("the Connect whose pin did not move answers %+v", got)
			}
			if !u.pinnedTo(t, "n") {
				t.Fatal("the pin moved")
			}
			keptRules(t, "after the Connect whose pin did not move", extra, never, decide)
			got = u.connect(t, entry.Revision)
			if got.Outcome != applications.ConnectOutcomeApplied {
				t.Fatalf("the next Connect answers %+v", got)
			}
			if !u.pinnedTo(t, "n1") || !u.markAtCurrentImage(t) {
				t.Fatal("the next Connect did not move the pin and the enrollment")
			}
			keptRules(t, "after the next Connect", extra, never, decide)
		})
	}
}

// A stop after a Connect's pin move, or after its rules and before its
// enrollment, leaves the enrollment at the old image. The person's Allow is
// recorded before the pin moves, so the program's next registration finishes
// the move and the person clicks once.
func TestConnectStoppedBeforeItsEnrollmentIsFinishedAtRegistration(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(u *personFolderUpdate, revision string)
	}{
		{"after_pin", func(u *personFolderUpdate, _ string) {
			if !u.run.f.a.allowStandingChangedProgram(u.run.ctx, u.program, buildSHA(u.builds["n1"]), func() error { return nil }) {
				t.Fatal("no standing question was applied")
			}
		}},
		{"after_rules", func(u *personFolderUpdate, revision string) {
			got := u.host.v3.connectManifest(u.run.ctx, u.run.f.panel, applications.ChangeRequest{Application: fixturePanelApp, ExpectedRevision: revision}, func() error { return nil })
			if got.Outcome != applications.ConnectOutcomeApplied && got.Outcome != applications.ConnectOutcomeUnchanged {
				t.Fatalf("the Connect's rules: %+v", got)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newPersonFolderUpdate(t, map[string]identity.Code{})
			extra, never, decide := u.notNowRules(t)
			before := u.run.d.currentAgentEnrollment(u.run.ctx, fixturePanelApp)
			if before.Enrollment == nil {
				t.Fatal("the app is not enrolled before the update")
			}
			entry := u.place(t, "n1")
			u.askChanged(t, "n", "n1")
			tc.stop(u, entry.Revision)
			if !u.pinnedTo(t, "n1") {
				t.Fatal("the pin did not move")
			}
			if u.markAtCurrentImage(t) {
				t.Fatal("the enrollment moved before the stop")
			}
			u.register(t)
			if !u.markAtCurrentImage(t) {
				t.Fatal("the registration after the stop did not finish the move")
			}
			keptRules(t, "after the registration", extra, never, decide)
			if open := u.run.f.a.changedProgramQuestion(u.program); open != "" {
				t.Fatalf("the question %s asks the person again", open)
			}
		})
	}
}

// A Connect of an unsigned image over a pin that records its maker changes
// no rights state and leaves the question open; Allow in the question's
// window then moves the pin and keeps every permit and Block.
func TestConnectOverSignedPinWithUnsignedImageLeavesQuestion(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{"n": personFolderMaker})
	a := u.run.f.a
	if pin := a.rights.policy.PinOf(u.run.ctx, u.subject); pin.Maker == "" {
		t.Fatalf("the signed app's pin records no maker: %+v", pin)
	}
	extra, never, decide := u.notNowRules(t)
	// The signed app's declared permits name its publisher; the path holds
	// the person's extra permit and Never.
	kept := func(when string) {
		t.Helper()
		if got := decide(extra); got != rwire.DecisionOutcomePermitted {
			t.Fatalf("%s: the extra permit decides %v", when, got)
		}
		if got := decide(never); got != rwire.DecisionOutcomeDenied {
			t.Fatalf("%s: the Never decides %v", when, got)
		}
	}
	if err := os.Rename(u.program, u.program+".previous"); err != nil {
		t.Fatal(err)
	}
	installPublisherApp(t, u.program, u.builds["unsigned"])
	reg := u.run.d.registerApplicationV3(u.run.ctx, u.subject, fileid.Self, u.program, "")
	t.Logf("registration of the unsigned image: %+v", reg)
	id := u.askChanged(t, "n", "unsigned")
	before := a.rights.policy.PinOf(u.run.ctx, u.subject)
	got := u.connect(t, u.revision(t))
	if got.Outcome == applications.ConnectOutcomeApplied || got.Outcome == applications.ConnectOutcomeUnchanged {
		t.Fatalf("the Connect over the signed pin answers %+v", got)
	}
	t.Logf("Connect: %+v", got)
	if after := a.rights.policy.PinOf(u.run.ctx, u.subject); after != before {
		t.Fatalf("the Connect moved the pin from %+v to %+v", before, after)
	}
	kept("after the Connect")
	if open := a.changedProgramQuestion(u.program); open != id {
		t.Fatalf("the open question is %q after the Connect, want %q", open, id)
	}
	if _, outcome, err := a.book.AnswerApplication(id, "keep"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	u.settled(t, id)
	if !u.pinnedTo(t, "unsigned") {
		t.Fatal("Allow in the window did not move the pin")
	}
	kept("after Allow")
}

// A Connect whose Allow could not be recorded leaves the question to its
// window: the person's later Allow there moves the pin and keeps every
// permit and Block.
func TestUnrecordedConnectAllowLeavesTheQuestionToItsWindow(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	a := u.run.f.a
	extra, never, decide := u.notNowRules(t)
	u.place(t, "n1")
	id := u.askChanged(t, "n", "n1")
	calls := 0
	authorize := func() error {
		if calls++; calls > 1 {
			return errors.New("the person's session ended")
		}
		return nil
	}
	if !a.allowStandingChangedProgram(u.run.ctx, u.program, buildSHA(u.builds["n1"]), authorize) {
		t.Fatal("no standing question was found")
	}
	if !u.pinnedTo(t, "n") || a.changedProgramQuestion(u.program) != id {
		t.Fatal("the unrecorded Allow moved the pin or closed the question")
	}
	if _, outcome, err := a.book.AnswerApplication(id, "keep"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	u.settled(t, id)
	if !u.pinnedTo(t, "n1") {
		t.Fatal("Allow in the window applied nothing after the unrecorded Connect")
	}
	keptRules(t, "after Allow", extra, never, decide)
}

// The administrator's entry is no answer of the person: its Connect of a
// changed unsigned image records no keep on the person's question, and the
// permits given to the earlier image leave as the pin moves. The Never stays.
func TestAdminConnectOfAChangedProgramKeepsNothingForThePerson(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	a := u.run.f.a
	extra, never, decide := u.notNowRules(t)
	entry := u.place(t, "n1")
	id := u.askChanged(t, "n", "n1")
	u.host.v3.applyAdminConnect(u.run.ctx, a.rights, fixturePanelApp, entry.Revision, identity.NormalizeSubjectProgram(u.program))
	for _, record := range append(a.book.List(true), a.book.List(false)...) {
		if record.ID == id && record.Option == "keep" {
			t.Fatalf("the administrator's Connect answered the question for the person: %+v", record)
		}
	}
	if !u.pinnedTo(t, "n1") {
		t.Fatal("the administrator's Connect did not move the pin to the connected image")
	}
	if got := decide(extra); got == rwire.DecisionOutcomePermitted {
		t.Fatal("the earlier image's permit stayed after the administrator's Connect")
	}
	if got := decide(never); got != rwire.DecisionOutcomeDenied {
		t.Fatalf("the Never decides %v", got)
	}
}

// connectionState is the Apps page's state of the fixture app.
func (u *personFolderUpdate) connectionState(t *testing.T) applications.ConnectionState {
	t.Helper()
	rows, _, err := u.run.d.connectionsSnapshot(u.run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Application == fixturePanelApp {
			return row.State
		}
	}
	t.Fatal("the Apps page has no row for the app")
	return ""
}

// A changed app answered Not now reads waiting_for_you; Connect is the
// Allow, and the next read is connected with every permit and Block kept.
func TestChangedProgramWaitsForYouRow(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	a := u.run.f.a
	extra, never, decide := u.notNowRules(t)
	entry := u.place(t, "n1")
	id := u.askChanged(t, "n", "n1")
	if _, outcome, err := a.book.AnswerApplication(id, "not_now"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	u.settled(t, id)
	if got := u.connectionState(t); got != applications.ConnectionStateWaitingForYou {
		t.Fatalf("after Not now the row reads %v", got)
	}
	if got := u.connect(t, entry.Revision); got.Outcome != applications.ConnectOutcomeApplied && got.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("Connect: %+v", got)
	}
	if got := u.connectionState(t); got == applications.ConnectionStateWaitingForYou {
		t.Fatalf("after the Allow the row reads %v", got)
	}
	keptRules(t, "after the Connect", extra, never, decide)
}

// A changed app that is not allowed yet reads waiting_for_you however its
// window ended: closed with no answer, or expired. An expired question is
// no No; the app's next need asks again.
func TestChangedProgramWaitsAfterAClosedOrExpiredWindow(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{})
	a := u.run.f.a
	u.place(t, "n1")
	id := u.askChanged(t, "n", "n1")
	if got := u.connectionState(t); got != applications.ConnectionStateWaitingForYou {
		t.Fatalf("with the window closed and no answer the row reads %v", got)
	}
	if err := a.book.SetKeyLifetime(asks.ProgramReviewKey, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	deadline := testWaitDeadline(t)
	for {
		if err := a.book.ExpireDue(); err != nil {
			t.Fatal(err)
		}
		if _, found, err := a.book.ApplicationRecord(id); err != nil || !found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the question did not expire")
		}
		time.Sleep(time.Millisecond)
	}
	if got := u.connectionState(t); got != applications.ConnectionStateWaitingForYou {
		t.Fatalf("after the question expired the row reads %v", got)
	}
	if err := a.book.SetKeyLifetime(asks.ProgramReviewKey, asks.DefaultPendingLifetime); err != nil {
		t.Fatal(err)
	}
	if again := u.askChanged(t, "n", "n1"); again == "" || again == id {
		t.Fatalf("the next need did not ask again: %q", again)
	}
}
