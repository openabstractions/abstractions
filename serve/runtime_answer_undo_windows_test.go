//go:build windows

package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsservice "github.com/openabstractions/abstraction-rights/go/authorization"
)

// The presenter may take back exactly one agent's lasting Allow: the
// occurrence its started claim shows. Undo then writes the person's own No
// for that agent on that exact target in the edit that removes the Allow,
// so the agent's next answer for it is refused; nothing else becomes the
// presenter's to edit.
func TestPresenterUndoesOnlyTheAgentAllowItShows(t *testing.T) {
	c, r := changeGateUnit(t, true)
	exe := testProgram(t)
	held, err := openPanelImage(context.Background(), fileid.Self, exe, fileid.FollowLocalLinks)
	if err != nil {
		t.Fatal(err)
	}
	r.panels.presenters = append(r.panels.presenters, held)
	r.panels.presenterPaths = append(r.panels.presenterPaths, exe)
	r.panels.imagePaths = append(r.panels.imagePaths, exe)
	peer, _ := applicationV3NativePeer(t)
	by, err := rightsSubjectOf(peer)
	if err != nil {
		t.Fatal(err)
	}
	book := c.asks.book
	app, agent := filepath.Join(t.TempDir(), "comfyui.exe"), filepath.Join(t.TempDir(), "helper.exe")
	const action, resource = "abstraction.model/lookup", "models"
	ask := func(key, resource string) asks.Record {
		permission, err := asks.NewPermissionRequest(asks.PermissionTarget{Account: r.owner, Program: app, Action: action, Resource: resource})
		if err != nil {
			t.Fatal(err)
		}
		record, _, err := book.AskPermissionFrom("runtime", "runtime", key, permission, listen.Seen{}, asks.Publisher{})
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	shown, other := ask("shown", resource), ask("other", "other-models")
	if shown.ID == other.ID {
		t.Fatal("two targets share one occurrence")
	}
	session := asks.PresentationSession{Account: r.owner, Session: "1"}
	claim, err := book.ClaimPresentation(session, shown.ID)
	if err != nil || claim.ID != shown.ID {
		claim, err = book.ClaimPresentation(session)
	}
	if err != nil || claim.ID != shown.ID {
		t.Fatalf("claim %+v %v", claim, err)
	}
	if ok, err := book.StartPresentation(session, claim.Token); !ok || err != nil {
		t.Fatal("the presentation did not start", err)
	}
	if err := c.AdmitAnswerUndo(t.Context(), peer, by, shown.ID); !errors.Is(err, rightsservice.ErrOperatorForbidden) {
		t.Fatalf("Undo of an unanswered question was admitted: %v", err)
	}
	for _, record := range []asks.Record{shown, other} {
		if _, _, err := book.AnswerApplicationAsResponder(record.ID, "allow", agent, func(asks.Record, string) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if renewed, err := book.RenewPresentation(session, claim.Token); err != nil || renewed.ID != shown.ID {
		t.Fatalf("the answered window lost its claim: %+v %v", renewed, err)
	}
	if err := c.AdmitAnswerUndo(t.Context(), peer, by, shown.ID); err != nil {
		t.Fatalf("the presenter could not undo the agent's Allow it shows: %v", err)
	}
	if err := c.AdmitAnswerUndo(t.Context(), peer, by, other.ID); !errors.Is(err, rightsservice.ErrOperatorForbidden) {
		t.Fatalf("the presenter could undo an answer it does not show: %v", err)
	}
	if err := c.Admit(t.Context(), peer, by); !errors.Is(err, rightsservice.ErrOperatorForbidden) {
		t.Fatalf("the presenter gained direct edits: %v", err)
	}
	// PrepareAnswerUndo reads the person's No and writes nothing. A No
	// whose action is unknown here fails the Undo's one edit: the Allow
	// stays and no No is saved.
	if err := r.policy.RegisterAction(action); err != nil {
		t.Fatal(err)
	}
	appSubject := rwire.Subject{Account: r.owner, Program: app}
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	permit := true
	if edit, err := r.policy.ChangeRules(snapshot.Revision, []rwire.PolicyRule{{Subject: appSubject, Action: action, Resource: resource, Permit: true}},
		rights.RuleEdit{Permit: &permit, By: rwire.Subject{Account: r.owner, Program: agent}, QuestionID: shown.ID}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the agent's Allow: %+v %v", edit, err)
	}
	no, err := c.PrepareAnswerUndo(t.Context(), by, shown.ID)
	if err != nil {
		t.Fatalf("the person's No was not read: %v", err)
	}
	name, err := asks.FirstUseAnswerResource(app, action, resource, "allow")
	if err != nil {
		t.Fatal(err)
	}
	if len(no.Rules) != 1 || no.Rules[0].Subject.Program != agent || no.Rules[0].Action != asks.AnswerAction || no.Rules[0].Resource != name || no.Rules[0].Permit {
		t.Fatalf("the person's No: %+v", no)
	}
	undo := func() rwire.PolicyEdit {
		t.Helper()
		snapshot, err := r.policy.OperatorSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		edit, _ := r.policy.RevokeAnswerPermitsContext(rights.WithAnswerUndoNo(t.Context(), no), snapshot.Revision, rwire.Subject{Account: r.owner, Program: agent}, appSubject, []string{action}, resource, shown.ID, func() error { return nil })
		return edit
	}
	if edit := undo(); edit.Outcome == rwire.PolicyEditOutcomeApplied {
		t.Fatal("an Undo whose No could not be written went ahead")
	}
	if d := r.policy.Decide(appSubject, action, resource); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("a refused Undo removed the Allow: %v", d.Outcome)
	}
	if read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: agent}, asks.AnswerAction, name); read.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatalf("a refused Undo saved the No: %+v", read)
	}
	if err := r.policy.RegisterAction(asks.AnswerAction); err != nil {
		t.Fatal(err)
	}
	if edit := undo(); edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the Undo: %+v", edit)
	}
	read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: agent}, asks.AnswerAction, name)
	if read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil || read.Record.Rule.Permit {
		t.Fatalf("the person's No for the agent on that target was not written: %+v", read)
	}
	if _, err := c.asks.exactDelegation(rwire.Subject{Account: r.owner, Program: agent}, app, action, resource, "allow"); !errors.Is(err, asksservice.ErrResponderForbidden) {
		t.Fatalf("the agent could still answer for that target: %v", err)
	}
	book.ReleasePresentation(session, claim.Token, true)
	if err := c.AdmitAnswerUndo(t.Context(), peer, by, shown.ID); !errors.Is(err, rightsservice.ErrOperatorForbidden) {
		t.Fatalf("Undo was admitted after the window closed: %v", err)
	}
}
