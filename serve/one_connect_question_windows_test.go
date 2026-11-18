//go:build windows

package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// connectQuestions are the Book's connect questions about program.
func connectQuestions(run *unsignedRun) []asks.Record {
	var out []asks.Record
	for _, r := range append(run.f.a.book.List(true), run.f.a.book.List(false)...) {
		if r.Key == asks.ConnectKey && r.Content != nil && strings.EqualFold(r.Content.Slots["program"], selfRegisteredSlot(run.subject.Program)) {
			out = append(out, r)
		}
	}
	return out
}

// A self-registering app with two manifest requests and an unheld name
// raises exactly one question, the connect question, asked about the app's
// program and listing both requests. Allow leaves the name permit and the
// app registered, with no second question. A second run presses the
// Panel's Connect on the held row instead and ends the same, with no open
// question.
func TestOneConnectQuestionConnectsAnApp(t *testing.T) {
	for _, press := range []bool{false, true} {
		run := newUnsignedRun(t, "ComfyUI")
		requests := []registration.RequestedPermission{
			allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model for you"),
			allowRequest(rights.ActionQuestionAsk, rights.ResourceAccount, "To check with you"),
		}
		raw := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: "comfyui", Title: "ComfyUI",
			Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}, Requests: requests})
		if err := os.WriteFile(run.program, manifestPE(raw, false), 0o600); err != nil {
			t.Fatal(err)
		}
		run.wireNamePending(t)
		for _, r := range requests {
			_ = run.f.a.rights.policy.RegisterAction(r.Action)
		}
		// The registration reads the requests with the account's definitions.
		run.d.v3.decode = (&applicationV3Gateway{policy: run.f.a.rights}).decoder
		run.f.a.rights.connectAsk = run.f.a.admitConnect
		run.f.a.rights.awaitConnect = run.f.a.awaitConnect
		host := &applicationsHost{directory: run.d, v3: &applicationV3Gateway{directory: run.d, policy: run.f.a.rights, asks: run.f.a}}
		run.d.allowTurnOn = func(ctx context.Context, name, revision string, authorize func() error) applications.ConnectResult {
			return host.turnOn(ctx, run.f.a.rights.self(), applications.ChangeRequest{Application: name, ExpectedRevision: revision}, authorize)
		}
		out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
		if out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != receiveNamePending {
			t.Fatalf("the registration was not held for the person's answer: %+v", out)
		}
		asked := connectQuestions(run)
		if len(asked) != 1 || len(receiveQuestions(run.selfRegisteredRun, run.subject.Program, "comfyui")) != 0 {
			t.Fatalf("the registration asked %d connect questions and a name question beside them", len(asked))
		}
		q := asked[0]
		lines := strings.Split(q.Content.Slots["requests"], asks.SelfRegisteredSeparator)
		if q.Content.Slots["name"] != "comfyui" || len(lines) != 2 {
			t.Fatalf("the question lists %q for %q", q.Content.Slots["requests"], q.Content.Slots["name"])
		}
		held := run.d.pending.get(run.program, "comfyui")
		if held == nil {
			t.Fatal("the registration is not held")
		}
		if press {
			rows := run.d.heldConnectionRows()
			if len(rows) != 1 || rows[0].Revision != held.revision() {
				t.Fatalf("the held app's row: %+v", rows)
			}
			// The Panel's Connect on the held row applies the registration,
			// writes the requests and answers the open question.
			pressed := host.turnOn(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: held.revision()}, func() error { return nil })
			if pressed.Outcome != applications.ConnectOutcomeApplied {
				t.Fatalf("Connect on the held row: %+v", pressed)
			}
		} else {
			answer(t, run.f, q.ID, "keep")
			select {
			case <-held.done:
			case <-t.Context().Done():
				t.Fatal("the allowed registration stayed held")
			}
		}
		e, _, ok := run.entry()
		if !ok || e.State != "enabled" {
			t.Fatalf("the app after the answer: %+v %v", e, ok)
		}
		if run.f.a.rights.decide(run.ctx, run.subject, grants.ApplicationReceiveAction, "app:comfyui").Outcome != rwire.DecisionOutcomePermitted {
			t.Fatal("the answer left no name permit")
		}
		// Allow writes the manifest's requests the question listed. The
		// rights decision reads the directory: the wait polls outside its
		// lock.
		deadline := testWaitDeadline(t)
		for run.f.a.rights.decide(run.ctx, run.subject, grants.ContentRemoveAction, grants.ContentRemoveAccount).Outcome != rwire.DecisionOutcomePermitted {
			if time.Now().After(deadline) {
				t.Fatal("the answer left no request permit")
			}
			time.Sleep(10 * time.Millisecond)
		}
		after := connectQuestions(run)
		if len(after) != 1 || after[0].Pending() {
			t.Fatalf("after the answer the Book holds %d connect questions: %+v", len(after), after)
		}
	}
}
