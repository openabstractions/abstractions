//go:build windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// newNamePendingRun is an unsigned applications@3 program whose name the
// person has not answered, with the runtime's name check, question and
// held-registration wiring.
func newNamePendingRun(t *testing.T) (*unsignedRun, string, *pendingNameRegistration) {
	t.Helper()
	run := newUnsignedRun(t, "ComfyUI")
	run.wireNamePending(t)
	out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	if out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != receiveNamePending {
		t.Fatalf("the first registration was not held for the name: %+v", out)
	}
	if _, _, ok := run.entry(); ok {
		t.Fatal("the unanswered name was registered")
	}
	asked := receiveQuestions(run.selfRegisteredRun, run.subject.Program, "comfyui")
	if len(asked) != 1 {
		t.Fatalf("the registration asked %d questions", len(asked))
	}
	if run.d.pending.count() != 1 {
		t.Fatalf("held registrations = %d", run.d.pending.count())
	}
	return run, asked[0], run.d.pending.get(run.program, "comfyui")
}

func (run *unsignedRun) wireNamePending(t *testing.T) {
	t.Helper()
	f := run.f
	f.a.rights.firstUse = f.a.admitFirstUse
	f.a.rights.awaitQuestions = f.a.awaitQuestions
	policy := f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	if err := policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	run.d.receiveGrant = f.a.rights.receiveGrant
	run.d.receiveAwait = f.a.rights.awaitReceiveName
	run.d.receiveGrantAsked = f.a.rights.receiveGrantAsked
	run.d.pendingLife = run.ctx
}

// waitOwnRow waits on the directory gate, the wait applications@3
// ObserveOwn holds, until the program's own registration reads present. It
// reports the error that ended the wait, or nil once the row is present.
func (run *unsignedRun) waitOwnRow(ctx context.Context, limit time.Duration) error {
	held, err := openOwnRegistrationImage(ctx, fileid.Self, run.program)
	if err != nil {
		return err
	}
	defer held.Close()
	found := false
	read := func() (bool, error) {
		rows, err := run.d.ownRegistrationRows(ctx, held)
		found = err == nil && len(rows) == 1 && rows[0].Name == "comfyui"
		return found, err
	}
	for !found {
		if _, err := run.d.gate.Wait(ctx, limit, watch.Probe{Read: read, Recheck: func() error { return nil }}); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

// A registration refused while its name waits for the person is applied
// after the person's Allow, with no second call, and the program's parked
// own-registration wait wakes with it.
func TestRegistrationCompletesOnAllow(t *testing.T) {
	run, question, _ := newNamePendingRun(t)
	ctx := t.Context()
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("the wait takes its limit from the test deadline")
	}
	woke := make(chan error, 1)
	go func() { woke <- run.waitOwnRow(ctx, min(time.Until(deadline), watch.MaxWait)) }()
	answer(t, run.f, question, "allow")
	snapshot, err := run.f.a.rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run.f.a.applyOperatorAllow(ctx, run.f.a.rights.self(), snapshot.Revision, question, func() error { return nil }); err != nil || out.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(out, err)
	}
	if err := <-woke; err != nil {
		t.Fatal("the own-registration wait ended without the registration:", err)
	}
	e, f, ok := run.entry()
	if !ok || e.State != "enabled" || !oasetup.SamePrograms(f.Source.Program, run.subject.Program) {
		t.Fatalf("the allowed registration: %+v %+v", e, f.Source)
	}
	if run.d.pending.count() != 0 {
		t.Fatal("the applied registration is still held")
	}
	if again := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, ""); again.Outcome != wire.ApplicationOutcomeApplied && again.Outcome != wire.ApplicationOutcomeConflict {
		t.Fatalf("the plug's next start after Allow: %+v", again)
	}
}

// A Deny drops the held registration, registers nothing and moves the
// program's own-registration cursor, which wakes its parked ObserveOwn.
func TestRegistrationHeldForNameDroppedOnDeny(t *testing.T) {
	run, question, held := newNamePendingRun(t)
	answer(t, run.f, question, "refuse")
	select {
	case <-held.done:
	case <-t.Context().Done():
		t.Fatal("the denied registration stayed held")
	}
	if run.d.pending.count() != 0 {
		t.Fatal("the denied registration stayed held")
	}
	if run.d.pending.drops(run.program) != 1 {
		t.Fatal("the Deny did not move the program's own-registration cursor")
	}
	// The plug's next registration meets the refusal itself and holds
	// nothing: it stops.
	if out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, ""); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "name" {
		t.Fatalf("the registration after the Deny: %+v", out)
	}
	if run.d.pending.count() != 0 {
		t.Fatal("a registration after the Deny was held")
	}
	if _, _, ok := run.entry(); ok {
		t.Fatal("a denied name was registered")
	}
}

// A runtime restart drops the held registration: an Allow after it applies
// nothing, and the program's next start registers.
func TestRegistrationHeldForNameDroppedOnRestart(t *testing.T) {
	run, question, held := newNamePendingRun(t)
	run.restart(t)
	<-held.done
	run.wireNamePending(t)
	if run.d.pending.count() != 0 {
		t.Fatal("a restart kept the held registration")
	}
	answer(t, run.f, question, "allow")
	snapshot, err := run.f.a.rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run.f.a.applyOperatorAllow(t.Context(), run.f.a.rights.self(), snapshot.Revision, question, func() error { return nil }); err != nil || out.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(out, err)
	}
	if _, _, ok := run.entry(); ok {
		t.Fatal("a registration held before the restart was applied")
	}
	if out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the next start after Allow: %+v", out)
	}
}

// An apply after Allow that does not register, here because the program's
// image changed, drops the request and moves the own-registration cursor.
func TestRegistrationHeldForNameDroppedWhenApplyFails(t *testing.T) {
	run, question, held := newNamePendingRun(t)
	policy := run.f.a.rights.policy
	var askedChanged atomic.Int32
	raise := policy.AskChangedProgram
	policy.AskChangedProgram = func(ctx context.Context, subject rwire.Subject, approved string, now rights.AppImage) bool {
		askedChanged.Add(1)
		return raise == nil || raise(ctx, subject, approved, now)
	}
	writeUnsignedImage(t, run.program, "ComfyUI", true)
	answer(t, run.f, question, "allow")
	snapshot, err := run.f.a.rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run.f.a.applyOperatorAllow(t.Context(), run.f.a.rights.self(), snapshot.Revision, question, func() error { return nil }); err != nil || out.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(out, err)
	}
	select {
	case <-held.done:
	case <-t.Context().Done():
		t.Fatal("the held registration was not settled")
	}
	if _, _, ok := run.entry(); ok {
		t.Fatal("a changed image was registered from the held request")
	}
	if run.d.pending.drops(run.program) != 1 {
		t.Fatal("the failed apply did not move the program's own-registration cursor")
	}
	// The person is asked about the changed program.
	if askedChanged.Load() == 0 {
		t.Fatal("the changed program raised no changed-program question")
	}
}

// newOperatorNamePendingRun is an unsigned app the person kept, re-pinned by
// the operator to a new image whose name the person has not answered.
func newOperatorNamePendingRun(t *testing.T) (*unsignedRun, string, string, *pendingNameRegistration) {
	t.Helper()
	run := newUnsignedRun(t, "ComfyUI")
	run.d.operator = func(program string) bool { return identity.SameSubjectProgram(program, run.f.panel.Program) }
	run.register(t)
	kept := run.keep(t)
	run.wireNamePending(t)
	updated := filepath.Join(filepath.Dir(filepath.Dir(run.program)), "0.8.0-r22", "launch-helper.exe")
	if err := os.MkdirAll(filepath.Dir(updated), 0o700); err != nil {
		t.Fatal(err)
	}
	writeUnsignedImage(t, updated, "ComfyUI", true)
	out := run.d.registerApplicationV3(run.ctx, run.f.panel, fileid.Self, updated, kept.Revision)
	if out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != receiveNamePending {
		t.Fatalf("the operator's registration was not held for the name: %+v", out)
	}
	asked := receiveQuestions(run.selfRegisteredRun, identity.NormalizeSubjectProgram(updated), "comfyui")
	if len(asked) != 1 {
		t.Fatalf("the operator's registration asked %d questions", len(asked))
	}
	held := run.d.pending.get(updated, "comfyui")
	if held == nil || held.via != "operator" || !oasetup.SamePrograms(held.subject.Program, run.f.panel.Program) {
		t.Fatalf("the operator's registration was not held as the operator's: %+v", held)
	}
	return run, updated, asked[0], held
}

// An operator's registration refused while the name waits is applied after
// the person's Allow, as the operator, through the same checks.
func TestOperatorRegistrationCompletesOnAllow(t *testing.T) {
	run, updated, question, held := newOperatorNamePendingRun(t)
	answer(t, run.f, question, "allow")
	snapshot, err := run.f.a.rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run.f.a.applyOperatorAllow(t.Context(), run.f.a.rights.self(), snapshot.Revision, question, func() error { return nil }); err != nil || out.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(out, err)
	}
	select {
	case <-held.done:
	case <-t.Context().Done():
		t.Fatal("the operator's held registration was not settled")
	}
	e, f, ok := run.entry()
	if !ok || e.State != "enabled" || !identity.SameSubjectProgram(f.Source.Program, updated) {
		t.Fatalf("the allowed operator registration: %+v %+v", e, f.Source)
	}
	if run.d.pending.count() != 0 {
		t.Fatal("the applied registration is still held")
	}
}

// A Deny drops the operator's held registration and registers nothing.
func TestOperatorRegistrationHeldForNameDroppedOnDeny(t *testing.T) {
	run, updated, question, held := newOperatorNamePendingRun(t)
	answer(t, run.f, question, "refuse")
	select {
	case <-held.done:
	case <-t.Context().Done():
		t.Fatal("the denied registration stayed held")
	}
	if run.d.pending.count() != 0 {
		t.Fatal("the denied registration stayed held")
	}
	if _, f, _ := run.entry(); identity.SameSubjectProgram(f.Source.Program, updated) {
		t.Fatal("a denied name was registered for the operator's program")
	}
}

// A Block written for the name while a request is held wins over a later
// Allow of the question: the apply meets the name check again and nothing
// registers.
func TestRegistrationHeldForNameBlockedBeforeAllow(t *testing.T) {
	run, question, held := newNamePendingRun(t)
	if err := run.f.a.rights.policy.Set(run.subject, grants.ApplicationReceiveAction, "app:comfyui", false); err != nil {
		t.Fatal(err)
	}
	answer(t, run.f, question, "allow")
	snapshot, err := run.f.a.rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = run.f.a.applyOperatorAllow(t.Context(), run.f.a.rights.self(), snapshot.Revision, question, func() error { return nil })
	select {
	case <-held.done:
	case <-t.Context().Done():
		t.Fatal("the held registration was not settled")
	}
	if _, _, ok := run.entry(); ok {
		t.Fatal("a blocked name was registered from the held request")
	}
}

// An Allow that lands before the program parks on its own registration
// still registers it, and the parked wait returns with the row.
func TestRegistrationCompletesOnAllowBeforeTheWait(t *testing.T) {
	run, question, _ := newNamePendingRun(t)
	ctx := t.Context()
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("the wait takes its limit from the test deadline")
	}
	answer(t, run.f, question, "allow")
	snapshot, err := run.f.a.rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run.f.a.applyOperatorAllow(ctx, run.f.a.rights.self(), snapshot.Revision, question, func() error { return nil }); err != nil || out.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal(out, err)
	}
	if err := run.waitOwnRow(ctx, min(time.Until(deadline), watch.MaxWait)); err != nil {
		t.Fatal("the own-registration wait ended without the registration:", err)
	}
}
