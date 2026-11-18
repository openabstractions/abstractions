package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// messageConsentRecord admits one first-use question through the owner the
// production caller uses and returns its pending record.
func messageConsentRecord(t *testing.T, run *selfRegisteredRun, subject rwire.Subject, action, resource string) asks.Record {
	t.Helper()
	id := ""
	if strings.HasPrefix(subject.Program, "remote:") {
		h := &applicationsHost{directory: run.d, messageRights: run.f.a.rights}
		if pending, err := h.pairedPermissionQuestion(context.Background(), subject, action, resource, strings.TrimPrefix(subject.Program, "remote:"), "Home PC", "agent.exe", &id); err != nil || !pending {
			t.Fatal("paired question", pending, err)
		}
	} else {
		id = run.f.a.admitFirstUse(context.Background(), subject, nil, action, resource)
	}
	record, found, err := run.f.a.book.ApplicationRecord(id)
	if err != nil || !found || !record.Pending() {
		t.Fatal("no pending question", action, resource, id, err)
	}
	return record
}

// AB-1m, VISION 2026-10-31: only the person allows one assistant to message
// or wake another, on this PC or from a paired one. Every enrolled
// assistant, a party to the pair or not, reads forbidden on those questions,
// never sees them listed, and leaves them pending without a permit.
func TestMessageConsentQuestionsStayWithThePerson(t *testing.T) {
	run := messagePartiesFixture(t)
	f := run.f
	if err := f.a.rights.policy.RegisterAction(grants.ApplicationMessageStartAction); err != nil {
		t.Fatal(err)
	}
	f.enroll(t, f.comfy)
	f.enroll(t, f.cli)
	messagePartyGrant(t, run, false, true)
	paired := rwire.Subject{Account: f.answerer.Account, Program: "remote:" + strings.Repeat("a", 64)}
	start := "app:receiver/start:" + strings.Repeat("b", 64)
	questions := []struct {
		name     string
		subject  rwire.Subject
		action   string
		resource string
	}{
		{"message", f.cli, ActionApplicationMessage, "app:receiver"},
		{"start", f.answerer, grants.ApplicationMessageStartAction, start},
		{"paired message", paired, ActionApplicationMessage, "app:receiver"},
		{"paired start", paired, grants.ApplicationMessageStartAction, start},
	}
	for _, q := range questions {
		t.Run(q.name, func(t *testing.T) {
			record := messageConsentRecord(t, run, q.subject, q.action, q.resource)
			for _, who := range []rwire.Subject{f.answerer, f.comfy, f.cli} {
				for _, option := range record.Options {
					if f.answerable(answerer{subject: who}, record, option) {
						t.Fatal("assistant may answer the person's question", who.Program, option)
					}
				}
				if outcome, _ := f.answer(answerer{subject: who}, record.ID, "allow"); outcome != "forbidden" {
					t.Fatal("assistant answer", who.Program, outcome)
				}
			}
			after, found, err := f.a.book.ApplicationRecord(record.ID)
			if err != nil || !found || !after.Pending() {
				t.Fatal("an assistant's attempt settled the person's question", after, err)
			}
			if got := f.decide(q.subject, q.action, q.resource); got != rwire.DecisionOutcomeNotGranted {
				t.Fatal("permit written without the person", got)
			}
		})
	}
}

// A stored exact delegation remains available as a Rights record. The party
// check refuses either message direction, and the preview keeps permission
// questions with the person even after the message permit is revoked.
func TestMessagingPairAndStoredExactDelegation(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "forward", true: "reverse"}[reverse], func(t *testing.T) {
			run := messagePartiesFixture(t)
			f := run.f
			f.stop(t)
			q := f.ask(t, f.comfy, inference.ActionComplete, "host:lemonade")
			resource, err := asks.FirstUseAnswerResource(canonicalSubjectProgram(f.comfy.Program), inference.ActionComplete, "host:lemonade", "allow")
			if err != nil {
				t.Fatal(err)
			}
			permit := true
			if _, err := f.a.rights.policy.ChangeRule(f.revision(t), f.answerer, asks.AnswerAction, resource, rights.RuleEdit{Permit: &permit, By: f.panel, TTL: 5 * time.Minute}, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			if grant, err := f.a.exactDelegation(f.answerer, f.comfy.Program, inference.ActionComplete, "host:lemonade", "allow"); err != nil || grant == nil {
				t.Fatal("control: exact delegation was not stored", err)
			}
			parties := asks.FirstUseParties(q, f.comfy.Program)
			messagePartyGrant(t, run, reverse, true)
			if err := f.a.checkAnswerParties(run.ctx, f.me(), parties); !errors.Is(err, asks.ErrAnswererForbidden) {
				t.Fatal("current messaging pair", err)
			}
			if outcome, _ := f.answer(f.me(), q.ID, "allow"); outcome != "forbidden" {
				t.Fatal("paired exact delegation answered", outcome)
			}
			messagePartyGrant(t, run, reverse, false)
			if err := f.a.checkAnswerParties(run.ctx, f.me(), parties); err != nil {
				t.Fatal("ended pair still refuses", err)
			}
			if outcome, _ := f.answer(f.me(), q.ID, "allow"); outcome != "forbidden" {
				t.Fatal("delegation bypassed the preview limit after the pair ended", outcome)
			}
		})
	}
}

// A program on this PC that sends to a paired one is asked about with
// its image, so the person's Allow for an unsigned sender is saved.
func TestLocalSenderToAPairedComputerKeepsItsAllow(t *testing.T) {
	run := messagePartiesFixture(t)
	a := run.f.a
	a.book.SetAuditSeq(func() (uint64, string, error) { return a.rights.policy.AuditMark(context.Background()) })
	sender := rwire.Subject{Account: run.f.answerer.Account, Program: filepath.Join(t.TempDir(), "sender.exe")}
	asked := writeImage(t, sender.Account, sender.Program, []byte("an unsigned sender"), time.Now())
	key, id := strings.Repeat("a", 64), ""
	h := &applicationsHost{directory: run.d, messageRights: a.rights}
	pending, err := h.pairedPermissionQuestion(run.ctx, sender, ActionApplicationMessage, messagePeerResource(key, "app:receiver"), key, "Home PC", "sender.exe", &id)
	if err != nil || !pending {
		t.Fatal(pending, err)
	}
	record, found, err := a.book.ApplicationRecord(id)
	if err != nil || !found || record.AskerImage == nil || record.AskerImage.Digest != asked.Digest {
		t.Fatalf("the question did not keep the asking image: %+v %v %v", record, found, err)
	}
	if _, outcome, err := a.book.AnswerLegacyApplicationAs(id, "allow", true, a.rights.self().Program, nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	if flight := waitAllowFlight(t, a, id); flight.outcome != allowSaved {
		t.Fatalf("completion %+v", flight)
	}
	if got := a.rights.decide(run.ctx, sender, ActionApplicationMessage, record.Permission.Targets[0].Resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the Allow is not in force: %+v", got)
	}
}
