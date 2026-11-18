//go:build windows

package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// carriedOutAllow answers the app's connect question with the person's
// Allow and waits until its Connect is carried out.
func (a *allowRun) carriedOutAllow(t *testing.T) asks.Record {
	t.Helper()
	q := selfRegisteredQuestion(t, a.f, a.d, allowApp)
	answer(t, a.f, q.ID, "keep")
	a.waitDone(t, q.ID)
	if applied, err := a.f.a.rights.policy.AppliedFirstUseAllowContext(a.ctx, q.ID); err != nil || !applied {
		t.Fatal("the Allow was not carried out", applied, err)
	}
	return mustRecord(t, a, q.ID)
}

// joined reports whether the app's registration would take a connect answer
// now, for the manifest it holds.
func (a *allowRun) joined(t *testing.T) (asks.Record, bool) {
	t.Helper()
	_, _, digest := a.d.shownManifest(a.ctx, allowApp, "Editor")
	return a.f.a.joinedConnect(a.ctx, a.d, a.program, allowApp, digest)
}

// The person's Allow on a connect question is joined only while it stands.
// After its Connect was carried out and the person undid it, the agent that
// registers again is asked.
func TestOneConnectJoinsOnlyAnAnswerThatStands(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	allowed := a.carriedOutAllow(t)
	// The person's Undo of the Connect takes the answer's permits.
	if _, err := a.f.a.rights.policy.RemoveConnectRules(a.ctx, allowApp, "", a.f.panel, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.joined(t); ok {
		t.Fatal("an undone Allow was joined")
	}
	agent1478Attach(t, a.selfRegisteredRun)
	a.d.operator = func(program string) bool { return oasetup.SamePrograms(program, a.f.panel.Program) }
	agent1478Set(t, a.selfRegisteredRun, allowApp, "", true)
	if q := agent1478Question(t, a.selfRegisteredRun, allowApp); q.ID == allowed.ID || !q.Pending() {
		t.Fatalf("the agent registering after the Undo was not asked: question %s pending %t", q.ID, q.Pending())
	}
}

// A Remove after the Allow leaves the answer unjoined; the person's own
// Connect clears the removal record and the answer from before the Remove
// stays unjoined.
func TestOneConnectRemoveAndOwnConnectLeaveTheEarlierAnswer(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	allowed := a.carriedOutAllow(t)
	revision := a.d.v3.entries[allowApp].Revision
	if err := a.d.v3.recordRemoval(a.ctx, a.d.v3.removalFor(allowApp, revision, time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.joined(t); ok {
		t.Fatal("an Allow the person's Remove came after was joined")
	}
	// The Remove takes the app's rules; the person's own Connect clears the
	// removal record.
	if _, err := a.f.a.rights.policy.RemoveConnectRules(a.ctx, allowApp, "", a.f.panel, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	a.d.mu.Lock()
	_, err := a.d.v3.dropRemoval(a.ctx, allowApp, revision)
	a.d.unlock()
	if err != nil {
		t.Fatal(err)
	}
	if joined, ok := a.joined(t); ok {
		t.Fatal("the answer from before the Remove was joined", joined.ID, allowed.ID)
	}
}

// A program whose path the question shortened, and an answer given for
// another image of the program, join nothing.
func TestOneConnectShortenedProgramOrOtherImageJoinsNothing(t *testing.T) {
	a := newAllowRun(t, nil)
	requests, purposes, digest := a.d.shownManifest(a.ctx, allowApp, "Editor")
	long := `C:\` + strings.Repeat("a", 240) + `\editor.exe`
	other := &rights.AskerImage{Account: a.subject.Account, Program: a.program, Digest: strings.Repeat("ab", 32), Size: 1, At: time.Now().UTC().Format(rights.StampFormat)}
	for _, c := range []struct {
		program string
		image   *rights.AskerImage
	}{{long, nil}, {a.program, other}} {
		key, err := selfRegisteredRequestKey()
		if err != nil {
			t.Fatal(err)
		}
		record, outcome, err := a.f.a.book.AskApplicationFrom(a.f.a.scope, a.f.a.display, key, asks.ConnectKey,
			map[string]string{"program": selfRegisteredSlot(c.program), "title": "Editor", "name": selfRegisteredSlot(allowApp), "requests": requests, "purposes": purposes, "digest": digest},
			listen.Seen{Why: "connect question fixture"}, asks.Publisher{Image: c.image})
		if err != nil || outcome != "pending" {
			t.Fatalf("admitting the question: %s %v", outcome, err)
		}
		answer(t, a.f, record.ID, "keep")
		if joined, ok := a.f.a.joinedConnect(a.ctx, a.d, c.program, allowApp, digest); ok {
			t.Fatal("the answer was joined", joined.ID, c.program, c.image != nil)
		}
	}
}

// A Remove that comes between the Allow's check and its Connect keeps the
// app removed: the Connect reads the removal records as it writes.
func TestOneConnectRemoveDuringTheAllowConnectsNothing(t *testing.T) {
	a := newAllowRun(t, allowRequests)
	name := a.k.selfName(allowApp)
	_, mark, ok := a.k.selfEntry(name)
	if !ok {
		t.Fatal("the app is not waiting")
	}
	revision := mark.registrationRevision()
	_, _, digest := a.d.shownManifest(a.ctx, allowApp, "Editor")
	removed := false
	authorize := func() error {
		if !removed {
			removed = true
			return a.d.v3.recordRemoval(a.ctx, a.d.v3.removalFor(allowApp, revision, time.Now()))
		}
		return nil
	}
	id := "0123456789abcdef0123456789abcdef"
	ctx := context.WithValue(a.ctx, connectAnswerKey{}, connectAnswer{id: id, retained: []string{id}, digest: digest})
	if result := a.d.allowTurnOn(ctx, allowApp, revision, authorize); result.Outcome == applications.ConnectOutcomeApplied {
		t.Fatalf("the Allow connected the app the person removed: %+v", result)
	}
	if !removed {
		t.Fatal("the Connect never asked for its authority")
	}
}

// A program named Claude.exe or OpenAbstractions.exe whose title could be
// taken for another app shows its file name with the extension and "(not
// registered)" in the question.
func TestQuestionTitleOfALookAlikeFileNameSaysNotRegistered(t *testing.T) {
	for _, file := range []string{"Claude.exe", "OpenAbstractions.exe"} {
		t.Run(file, func(t *testing.T) {
			a := newAllowRun(t, nil)
			program := filepath.Join(t.TempDir(), file)
			writeAllowManifestTitled(t, program, "Comfy-UI", []registration.RequestedPermission{
				allowRequest(grants.ContentRemoveAction, grants.ContentRemoveAccount, "To pick a model"),
			})
			seedPendingSelfRegistration(t, a.ctx, a.d, allowApp, program)
			if q := selfRegisteredQuestion(t, a.f, a.d, allowApp); q.Content == nil || q.Content.Slots["title"] != file+" (not registered)" {
				t.Fatalf("the question shows %+v", q.Content)
			}
		})
	}
}
