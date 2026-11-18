//go:build windows

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// requestTarget is the action and resource of r.
func requestTarget(t *testing.T, r registration.RequestedPermission) (string, string) {
	t.Helper()
	var resource string
	if err := json.Unmarshal([]byte(r.Resource), &resource); err != nil {
		t.Fatal(err)
	}
	return r.Action, resource
}

// permittedNow reports whether the rights decision permits s action on
// resource. The decision reads the directory, so callers poll it outside
// the directory's lock.
func permittedNow(run *unsignedRun, s rwire.Subject, action, resource string) bool {
	return run.f.a.rights.decide(run.ctx, s, action, resource).Outcome == rwire.DecisionOutcomePermitted
}

// waitPermitted waits until run's program is permitted every request and,
// with name, holds its name.
func waitPermitted(t *testing.T, run *unsignedRun, requests []registration.RequestedPermission, name bool) {
	t.Helper()
	deadline := testWaitDeadline(t)
	for {
		missing := ""
		if name && !permittedNow(run, run.subject, grants.ApplicationReceiveAction, "app:comfyui") {
			missing = "the name"
		}
		for _, r := range requests {
			if action, resource := requestTarget(t, r); !permittedNow(run, run.subject, action, resource) {
				missing = action
			}
		}
		if missing == "" {
			return
		}
		if time.Now().After(deadline) {
			image, _ := imagePin(t, run.program)
			for _, r := range requests {
				action, resource := requestTarget(t, r)
				t.Logf("%s: decision %+v rule %+v", action, run.f.a.rights.decide(run.ctx, run.subject, action, resource), run.f.a.rights.policy.ReadRule(run.subject, action, resource))
			}
			t.Fatalf("%s is not permitted; pin %+v, image %s", missing, run.f.a.rights.policy.PinOf(run.ctx, run.subject), image)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// holdsOwnName fails unless run's program holds the name comfyui by its own
// permit, and nobody else holds it.
func holdsOwnName(t *testing.T, run *unsignedRun) {
	t.Helper()
	holder, held, err := run.f.a.rights.policy.ExclusiveHolder(run.ctx, run.subject.Account, grants.ApplicationReceiveAction, "app:comfyui")
	if err != nil || !held || !identity.SameSubjectProgram(holder.Program, run.subject.Program) {
		t.Fatalf("the name is held by %+v (held %t, %v)", holder, held, err)
	}
}

// askedAndAllowed registers run's program, which waits for its connect
// question, and answers it Allow. It returns the question.
func askedAndAllowed(t *testing.T, run *unsignedRun) asks.Record {
	t.Helper()
	out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	if out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != receiveNamePending {
		t.Fatalf("the registration was not held for the person's answer: %+v", out)
	}
	asked := connectQuestions(run)
	if len(asked) != 1 {
		t.Fatalf("the registration asked %d connect questions", len(asked))
	}
	held := run.d.pending.get(run.program, "comfyui")
	if held == nil {
		t.Fatal("the registration is not held")
	}
	answer(t, run.f, asked[0].ID, "keep")
	select {
	case <-held.done:
	case <-t.Context().Done():
		t.Fatal("the held registration stayed held")
	}
	return asked[0]
}

// updatedAndAllowed installs an update of run's program whose manifest
// declares requests and registers it. The changed unsigned image waits for
// the person, who allows it with Connect on the app's row, and every request
// is then permitted.
func updatedAndAllowed(t *testing.T, run *unsignedRun, requests []registration.RequestedPermission) {
	t.Helper()
	for _, r := range requests {
		_ = run.f.a.rights.policy.RegisterAction(r.Action)
	}
	writeConnectManifest(t, run, requests, 3000)
	if out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the update's registration: %+v", out)
	}
	e, _, ok := run.entry()
	if !ok {
		t.Fatal("the update is not registered")
	}
	host := &applicationsHost{directory: run.d, v3: &applicationV3Gateway{directory: run.d, policy: run.f.a.rights, asks: run.f.a}}
	result := host.turnOn(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: e.Revision}, func() error { return nil })
	if result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect on the updated app's row: %+v", result)
	}
	waitPermitted(t, run, requests, true)
}

// An unsigned app connected with no requests holds its name under the pin
// of the image the person allowed. Its update then asks for one request, and
// the person's Allow writes it: the name permit written with the first Allow
// does not refuse the second.
func TestOneConnectUnsignedAppWithoutRequestsHoldsALaterRequest(t *testing.T) {
	run := newOneConnectRun(t, nil)
	askedAndAllowed(t, run)
	waitPermitted(t, run, nil, true)
	holdsOwnName(t, run)
	image, _ := imagePin(t, run.program)
	if pin := run.f.a.rights.policy.PinOf(run.ctx, run.subject); pin.Digest != image {
		t.Fatalf("the name permit is written without the allowed image's pin: %+v", pin)
	}
	// The same image registers again and asks nothing.
	if out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the same image's registration: %+v", out)
	}
	run.noQuestion(t)
	if got := connectQuestions(run); len(got) != 1 {
		t.Fatalf("the same image raised %d connect questions", len(got))
	}
	updatedAndAllowed(t, run, []registration.RequestedPermission{
		allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model for you"),
	})
	holdsOwnName(t, run)
}

// A runtime stopped after the Allow's registration was published and before
// its rights edit leaves the app registered without its name. Another
// program asking for the name meanwhile gets nothing. The app's next
// registration after the restart holds the name and both requests, with no
// second question.
func TestOneConnectStopAfterThePublishHoldsNameAndRequestsNext(t *testing.T) {
	requests := []registration.RequestedPermission{
		allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model for you"),
		allowRequest(rights.ActionQuestionAsk, rights.ResourceAccount, "To check with you"),
	}
	run := newOneConnectRun(t, requests)
	// The runtime stops before the registration's after-work runs.
	stopped := false
	run.d.connectAllowed = func(_ context.Context, _, _, _ string) { stopped = true }
	first := askedAndAllowed(t, run)
	if !stopped {
		t.Fatal("the Allow's registration ran no after-work")
	}
	if e, _, ok := run.entry(); !ok || e.State != "enabled" {
		t.Fatalf("the Allow's registration was not published: %+v %t", e, ok)
	}
	if _, held, _ := run.f.a.rights.policy.ExclusiveHolder(run.ctx, run.subject.Account, grants.ApplicationReceiveAction, "app:comfyui"); held {
		t.Fatal("the name was written outside the Allow's rights edit")
	}
	// Another program registers under the same name in the gap.
	other := filepath.Join(t.TempDir(), "other-helper.exe")
	raw, err := os.ReadFile(run.program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	otherSubject := rwire.Subject{Account: run.subject.Account, Program: identity.NormalizeSubjectProgram(other)}
	if out := run.d.registerApplicationV3(run.ctx, otherSubject, fileid.Self, other, ""); out.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatalf("another program registered the waiting app's name: %+v", out)
	}
	if permittedNow(run, otherSubject, grants.ApplicationReceiveAction, "app:comfyui") {
		t.Fatal("another program was given the name")
	}
	run.restart(t)
	wireOneConnect(t, run, requests)
	out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	if out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the registration after the restart: %+v", out)
	}
	waitPermitted(t, run, requests, true)
	holdsOwnName(t, run)
	if permittedNow(run, otherSubject, grants.ApplicationReceiveAction, "app:comfyui") {
		t.Fatal("another program holds the name")
	}
	for _, q := range connectQuestions(run) {
		if q.ID != first.ID {
			t.Fatalf("the app was asked again: %+v", q.Content.Slots)
		}
	}
}

// A runtime stopped after the person's Allow and before the held
// registration was published holds nothing. The app's next registration
// after the restart joins the answer and holds its name and its request,
// with no second question.
func TestOneConnectStopBeforeThePublishHoldsNameAndRequestsNext(t *testing.T) {
	requests := []registration.RequestedPermission{
		allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model for you"),
	}
	run := newOneConnectRun(t, requests)
	out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	if out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != receiveNamePending {
		t.Fatalf("the registration was not held for the person's answer: %+v", out)
	}
	asked := connectQuestions(run)
	if len(asked) != 1 {
		t.Fatalf("the registration asked %d connect questions", len(asked))
	}
	// The runtime stops with the registration held; the Book keeps the
	// question and records the person's Allow.
	run.restart(t)
	wireOneConnect(t, run, requests)
	answer(t, run.f, asked[0].ID, "keep")
	if _, _, ok := run.entry(); ok {
		t.Fatal("the held registration was published without a runtime")
	}
	out = run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	if out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the registration after the restart: %+v", out)
	}
	waitPermitted(t, run, requests, true)
	holdsOwnName(t, run)
	if got := connectQuestions(run); len(got) != 1 || got[0].ID != asked[0].ID {
		t.Fatalf("the app was asked %d connect questions", len(got))
	}
}

// A kept Allow of 0.9.0 or .48 left the name permit without an image pin.
// The app's update asks for a new request, and the person's Allow writes
// it beside the earlier permits, which stay.
func TestOneConnectEarlierUnpinnedNameHoldsALaterRequest(t *testing.T) {
	kept := []registration.RequestedPermission{
		allowRequest(rights.ActionQuestionAsk, rights.ResourceAccount, "To check with you"),
	}
	for _, earlier := range [][]registration.RequestedPermission{nil, kept} {
		run := newOneConnectRun(t, earlier)
		earlierConnectState(t, run, earlier)
		if pin := run.f.a.rights.policy.PinOf(run.ctx, run.subject); pin.Digest != "" {
			t.Fatalf("the earlier version's permits carry a pin: %+v", pin)
		}
		connectedWithoutQuestion(t, run, earlier)
		updatedAndAllowed(t, run, append(append([]registration.RequestedPermission{}, earlier...),
			allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model for you")))
		holdsOwnName(t, run)
	}
}

// Not now grants nothing, and a request the person set to Never stays
// Never under the Allow that writes the name and the other request.
func TestOneConnectNoStaysNo(t *testing.T) {
	requests := []registration.RequestedPermission{
		allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model for you"),
		allowRequest(rights.ActionQuestionAsk, rights.ResourceAccount, "To check with you"),
	}
	run := newOneConnectRun(t, requests)
	out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	if out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != receiveNamePending {
		t.Fatalf("the registration was not held for the person's answer: %+v", out)
	}
	asked := connectQuestions(run)
	held := run.d.pending.get(run.program, "comfyui")
	if len(asked) != 1 || held == nil {
		t.Fatalf("the registration asked %d connect questions", len(asked))
	}
	answer(t, run.f, asked[0].ID, "not_now")
	select {
	case <-held.done:
	case <-t.Context().Done():
		t.Fatal("the held registration stayed held")
	}
	if _, held, _ := run.f.a.rights.policy.ExclusiveHolder(run.ctx, run.subject.Account, grants.ApplicationReceiveAction, "app:comfyui"); held {
		t.Fatal("Not now granted the name")
	}
	// Asking the person is permitted by an account default; the other
	// request needs the Allow.
	if action, resource := requestTarget(t, requests[0]); permittedNow(run, run.subject, action, resource) {
		t.Fatalf("Not now granted %s", action)
	}

	run = newOneConnectRun(t, requests)
	never, neverOn := requestTarget(t, requests[0])
	if err := run.f.a.rights.policy.Set(run.subject, never, neverOn, false); err != nil {
		t.Fatal(err)
	}
	askedAndAllowed(t, run)
	waitPermitted(t, run, requests[1:], true)
	holdsOwnName(t, run)
	if d := run.f.a.rights.decide(run.ctx, run.subject, never, neverOn); d.Outcome != rwire.DecisionOutcomeDenied {
		t.Fatalf("the request set to Never reads %s after Allow", d.Outcome)
	}
}
