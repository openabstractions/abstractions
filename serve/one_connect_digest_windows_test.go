//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"regexp"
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
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// writeConnectManifest writes run's program with a comfyui manifest whose
// requests are requests and whose start deadline is deadline.
func writeConnectManifest(t *testing.T, run *unsignedRun, requests []registration.RequestedPermission, deadline int32) {
	t.Helper()
	raw := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: "comfyui", Title: "ComfyUI",
		Host: registration.HostRecipe{ReadinessDeadlineMs: deadline}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}, Requests: requests})
	if err := os.WriteFile(run.program, manifestPE(raw, false), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newOneConnectRun is a self-registering comfyui run wired for the connect
// question with the real rights policy, Asks Book and Turn on.
func newOneConnectRun(t *testing.T, requests []registration.RequestedPermission) *unsignedRun {
	t.Helper()
	run := newUnsignedRun(t, "ComfyUI")
	writeConnectManifest(t, run, requests, 1000)
	wireOneConnect(t, run, requests)
	return run
}

// wireOneConnect wires run's directory and rights for the connect question.
func wireOneConnect(t *testing.T, run *unsignedRun, requests []registration.RequestedPermission) {
	t.Helper()
	run.wireNamePending(t)
	for _, r := range requests {
		_ = run.f.a.rights.policy.RegisterAction(r.Action)
	}
	run.d.v3.decode = (&applicationV3Gateway{policy: run.f.a.rights}).decoder
	run.f.a.rights.connectAsk = run.f.a.admitConnect
	run.f.a.rights.awaitConnect = run.f.a.awaitConnect
	host := &applicationsHost{directory: run.d, v3: &applicationV3Gateway{directory: run.d, policy: run.f.a.rights, asks: run.f.a}}
	run.d.allowTurnOn = func(ctx context.Context, name, revision string, authorize func() error) applications.ConnectResult {
		return host.turnOn(ctx, run.f.a.rights.self(), applications.ChangeRequest{Application: name, ExpectedRevision: revision}, authorize)
	}
}

// An Allow counts for the manifest digest its question showed. The app's
// manifest changes while the question waits: its requests read the same
// words and the manifest differs. The Allow grants neither the name nor a
// request. The held registration drops, and the app's next registration
// asks the person again about the manifest the program now carries.
func TestOneConnectAllowCountsForTheDigestItShowed(t *testing.T) {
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
	if len(asked) != 1 {
		t.Fatalf("the registration asked %d connect questions", len(asked))
	}
	first := asked[0]
	held := run.d.pending.get(run.program, "comfyui")
	if held == nil {
		t.Fatal("the registration is not held")
	}
	writeConnectManifest(t, run, requests, 2000)
	answer(t, run.f, first.ID, "keep")
	select {
	case <-held.done:
	case <-t.Context().Done():
		t.Fatal("the held registration stayed held")
	}
	// The app's next registration carries the changed manifest.
	out = run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	if out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != receiveNamePending {
		t.Fatalf("the changed manifest's registration was not held for the person's answer: %+v", out)
	}
	var again []string
	for _, q := range connectQuestions(run) {
		if q.Pending() && q.ID != first.ID {
			again = append(again, q.ID)
		}
	}
	if len(again) != 1 {
		t.Fatalf("the changed manifest raised %d new questions", len(again))
	}
	q := connectQuestions(run)
	for _, r := range q {
		if r.ID == again[0] && (r.Content.Slots["requests"] != first.Content.Slots["requests"] || r.Content.Slots["digest"] == first.Content.Slots["digest"]) {
			t.Fatalf("the new question shows %+v after %+v", r.Content.Slots, first.Content.Slots)
		}
	}
	if e, _, ok := run.entry(); ok && e.State == "enabled" {
		t.Fatal("the Allow for the earlier manifest connected the changed one")
	}
	for _, g := range [][2]string{{grants.ApplicationReceiveAction, "app:comfyui"}, {grants.ContentRemoveAction, grants.ContentRemoveAccount}} {
		if run.f.a.rights.decide(run.ctx, run.subject, g[0], g[1]).Outcome == rwire.DecisionOutcomePermitted {
			t.Fatalf("the Allow for the earlier manifest granted %s", g[0])
		}
	}
}

// earlierConnectState writes what a 0.9.0 or .48 runtime left for comfyui
// after the person's Allow: the answered Keep question in the form those
// versions wrote, which holds no manifest digest, the name permit and the
// permits of the requests it listed. The runtime then starts again.
func earlierConnectState(t *testing.T, run *unsignedRun, requests []registration.RequestedPermission) {
	t.Helper()
	key, err := selfRegisteredRequestKey()
	if err != nil {
		t.Fatal(err)
	}
	record, outcome, err := run.f.a.book.AskApplicationFrom(run.f.a.scope, run.f.a.display, key, asks.ConnectKey,
		map[string]string{"program": selfRegisteredSlot(run.subject.Program), "title": "ComfyUI", "name": "comfyui", "requests": "", "purposes": ""},
		listen.Seen{Why: "earlier version fixture"}, asks.Publisher{})
	if err != nil || outcome != "pending" {
		t.Fatalf("admitting the question: %s %v", outcome, err)
	}
	asEarlierKeep(t, run.f.bookPath, record)
	answer(t, run.f, record.ID, "keep")
	rules := []installationRule{{Action: grants.ApplicationReceiveAction, Resource: "app:comfyui"}}
	for _, r := range requests {
		var resource string
		if err := json.Unmarshal([]byte(r.Resource), &resource); err != nil {
			t.Fatal(err)
		}
		rules = append(rules, installationRule{Action: r.Action, Resource: resource})
	}
	for _, rule := range rules {
		if err := run.f.a.rights.setRuleOnce(run.subject, rule, connectAllowedWhy); err != nil {
			t.Fatal(err)
		}
	}
	run.restart(t)
	wireOneConnect(t, run, requests)
	kept, found, err := run.f.a.book.ApplicationRecord(record.ID)
	if err != nil || !found || kept.Key != asks.SelfRegisteredKey || kept.Option != "keep" || kept.Content == nil || kept.Content.Slots["digest"] != "" {
		t.Fatalf("the earlier record reads %+v %v %v", kept, found, err)
	}
}

// connectedWithoutQuestion registers run's program and fails unless the
// registration applies with no connect question and every request permitted.
func connectedWithoutQuestion(t *testing.T, run *unsignedRun, requests []registration.RequestedPermission) {
	t.Helper()
	out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	if out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the registration: %+v", out)
	}
	if asked := connectQuestions(run); len(asked) != 0 {
		t.Fatalf("the registration asked %d connect questions: %+v", len(asked), asked[0].Content.Slots)
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatalf("the Book holds an open question: %+v", open[0])
	}
	for _, r := range requests {
		var resource string
		_ = json.Unmarshal([]byte(r.Resource), &resource)
		if run.f.a.rights.decide(run.ctx, run.subject, r.Action, resource).Outcome != rwire.DecisionOutcomePermitted {
			t.Fatalf("%s is no longer permitted", r.Action)
		}
	}
}

// A kept Allow from 0.9.0 or .48, whose record holds no digest, still
// counts for what it allowed: the app registers with no question.
func TestOneConnectKeptAllowFromAnEarlierVersionCounts(t *testing.T) {
	requests := []registration.RequestedPermission{
		allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model for you"),
	}
	run := newOneConnectRun(t, requests)
	earlierConnectState(t, run, requests)
	connectedWithoutQuestion(t, run, requests)
}

// An update of an app kept under 0.9.0 or .48 that asks for nothing new
// raises no question: the new image with the same requests registers.
func TestOneConnectUpdateAskingNothingNewRaisesNoQuestion(t *testing.T) {
	requests := []registration.RequestedPermission{
		allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model for you"),
	}
	run := newOneConnectRun(t, requests)
	earlierConnectState(t, run, requests)
	connectedWithoutQuestion(t, run, requests)
	writeConnectManifest(t, run, requests, 2000)
	connectedWithoutQuestion(t, run, requests)
}

// An agent enrollment's Allow counts for the manifest digest its connect
// question showed. With the same manifest the Allow writes the requests the
// question listed; after the manifest changed under the question, with its
// requests reading the same words, the Allow enrolls the agent and grants no
// request.
func TestOneConnectAgentAllowCountsForTheDigestItShowed(t *testing.T) {
	for _, changed := range []bool{false, true} {
		a := newAllowRun(t, allowRequests[:2])
		name := a.k.selfName(allowApp)
		v, mark, ok := a.k.selfEntry(name)
		if !ok {
			t.Fatal("the app is not waiting")
		}
		// The app was kept by an earlier version's question, which grants
		// no request.
		key, err := selfRegisteredRequestKey()
		if err != nil {
			t.Fatal(err)
		}
		record, outcome, err := a.f.a.book.AskApplicationFrom(a.f.a.scope, a.f.a.display, key, asks.ConnectKey,
			map[string]string{"program": mark.boundProgram(v), "title": "Editor", "name": allowApp, "requests": "", "purposes": ""},
			listen.Seen{Why: "earlier version fixture"}, asks.Publisher{})
		if err != nil || outcome != "pending" {
			t.Fatalf("admitting the question: %s %v", outcome, err)
		}
		asEarlierKeep(t, a.f.bookPath, record)
		id := record.ID
		if !a.k.setQuestion(name, mark.boundProgram(v), id, mark.registrationRevision()) {
			t.Fatal("the earlier question was not recorded with the registration")
		}
		answer(t, a.f, id, "keep")
		a.k.apply(mustRecord(t, a, id), name, mark.boundProgram(v))
		if a.state() != "enabled" || a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) {
			t.Fatalf("the kept app: state %s", a.state())
		}
		agent1478Attach(t, a.selfRegisteredRun)
		a.d.operator = func(program string) bool { return oasetup.SamePrograms(program, a.f.panel.Program) }
		agent1478Set(t, a.selfRegisteredRun, allowApp, "", true)
		q := agent1478Question(t, a.selfRegisteredRun, allowApp)
		if q.Content == nil || q.Content.Slots["requests"] == "" || q.Content.Slots["digest"] == "" {
			t.Fatalf("the agent's connect question shows %+v", q.Content)
		}
		if changed {
			// The app's manifest is republished under the question.
			a.d.mu.Lock()
			f := a.d.v3.files[allowApp]
			f.Digest = strings.Repeat("0", len(f.Digest))
			a.d.v3.files[allowApp] = f
			a.d.mu.Unlock()
		}
		answer(t, a.f, q.ID, "keep")
		agent1478Wait(t, a.selfRegisteredRun, allowApp, "enrolled")
		granted := func() bool { return a.permitted(t, grants.ContentRemoveAction, grants.ContentRemoveAccount) }
		if changed {
			if granted() {
				t.Fatal("the Allow for the earlier manifest granted a request")
			}
			continue
		}
		// The rights decision reads the directory: the wait polls outside
		// its lock.
		deadline := testWaitDeadline(t)
		for !granted() {
			if time.Now().After(deadline) {
				d1 := a.f.a.rights.decide(a.ctx, a.subject, grants.ContentRemoveAction, grants.ContentRemoveAccount)
				d2 := a.f.a.rights.decide(a.ctx, a.subject, rights.ActionQuestionAsk, rights.ResourceAccount)
				t.Fatalf("the Allow wrote no request: %+v %+v subject %+v", d1, d2, a.subject)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

var earlierNameSlot = regexp.MustCompile(`"name":"[^"]*",`)

// asEarlierKeep rewrites the waiting connect question record in the Book at
// path to the key and slots 0.9.0 and .48 wrote for it, whose words and
// options the connect question kept. The record holds no manifest digest.
func asEarlierKeep(t *testing.T, path string, record asks.Record) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(raw, []byte(`"id":"`+record.ID+`"`))
	if start < 0 {
		t.Fatal("the Book does not hold the question")
	}
	end := len(raw)
	if next := bytes.Index(raw[start+1:], []byte(`"id":"`)); next >= 0 {
		end = start + 1 + next
	}
	from, to := []byte(`"key":"`+asks.ConnectKey+`"`), []byte(`"key":"`+asks.SelfRegisteredKey+`"`)
	if !bytes.Contains(raw[start:end], from) {
		t.Fatal("the question lacks the connect key")
	}
	span := bytes.Replace(raw[start:end], from, to, 1)
	// The earlier question had no name slot.
	span = earlierNameSlot.ReplaceAll(span, nil)
	raw = append(append(append([]byte{}, raw[:start]...), span...), raw[end:]...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
