package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/probe"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// undoneRules serves rule reads from a fixed list with their setters.
type undoneRules struct {
	assistantRules
	records []rightsclient.RuleRecord
}

func (u undoneRules) ReadRuleContext(_ context.Context, s rightsclient.Subject, action, resource string) (rightsclient.RuleRead, error) {
	for i, r := range u.records {
		if r.Rule.Subject == s && r.Rule.Action == action && r.Rule.Resource == resource {
			return rightsclient.RuleRead{Outcome: rightsclient.RuleReadOutcomeFound, Revision: "rev-1", Record: &u.records[i]}, nil
		}
	}
	return rightsclient.RuleRead{Outcome: rightsclient.RuleReadOutcomeUnknown, Revision: "rev-1"}, nil
}

// An agent's lasting Allow reads ", undone" in Activity once the person's
// No for that agent stands and the Allow's permit is gone. A No beside a
// permit still in force leaves the row as it was.
func TestActivityMarksAnUndoneAgentAllow(t *testing.T) {
	dir := t.TempDir()
	app, agent, panelProgram := filepath.Join(dir, "comfyui.exe"), filepath.Join(dir, "claude.exe"), filepath.Join(dir, "Abstraction Panel.exe")
	account := probe.Self().Account
	const action, resource = "abstraction.inference/complete", "host:llama"
	permission, err := asks.NewPermissionRequest(askclient.PermissionTarget{Account: account, Program: app, Action: action, Resource: resource})
	if err != nil {
		t.Fatal(err)
	}
	name, err := asks.FirstUseAnswerResource(app, action, resource, "allow")
	if err != nil {
		t.Fatal(err)
	}
	no := rightsclient.RuleRecord{Rule: rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: account, Program: agent}, Action: asks.AnswerAction, Resource: name, Permit: false},
		SetBy: rightsclient.Subject{Account: account, Program: panelProgram}}
	permit := rightsclient.RuleRecord{Rule: rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: account, Program: app}, Action: action, Resource: resource, Permit: true},
		SetBy: rightsclient.Subject{Account: account, Program: agent}}
	answers := &answerAuditFake{page: asksapi.AnswerEntryPage{Outcome: askclient.OperatorPageOutcomePage, Complete: true, Answers: []asksapi.AnswerEntry{
		{ID: "a1", Kind: asksapi.AnswerKindQuestion, Key: asks.FirstUseKey, Asker: "openabstractions", About: app, Option: "allow", Label: "allow", AnsweredBy: askclient.AnswererResponder, Answerer: agent, AnsweredMs: 1000},
	}}, contents: map[string]*asksapi.CatalogueContent{"a1": {Slots: map[string]string{}, Permission: &permission}}}
	restoreAnswers, restoreRules := answerAuditOperator, assistantRuleOperator
	t.Cleanup(func() { answerAuditOperator, assistantRuleOperator = restoreAnswers, restoreRules })
	answerAuditOperator = func(context.Context) (answerAuditReader, error) { return answers, nil }
	apps := &setupApplicationsFake{page: fwire.ApplicationPage{Outcome: fwire.ApplicationOutcomePage}}
	for _, c := range []struct {
		records []rightsclient.RuleRecord
		want    string
	}{
		{[]rightsclient.RuleRecord{permit}, "claude (not registered) answered Allow"},
		{[]rightsclient.RuleRecord{no, permit}, "claude (not registered) answered Allow"},
		{[]rightsclient.RuleRecord{no}, "claude (not registered) answered Allow, undone"},
	} {
		assistantRuleOperator = func() assistantRules { return undoneRules{records: c.records} }
		r := panelRequest(t, (&servicePanel{setupApps: apps}).handler("test-key"), "/activity/answers", nil)
		page := decodePanel[activityPage](t, r.Code, r.Body.Bytes())
		if len(page.Events) != 1 || page.Events[0].Result != c.want {
			t.Fatalf("rules %d: %+v, want %q", len(c.records), page.Events, c.want)
		}
	}
}
