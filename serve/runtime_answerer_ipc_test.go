package main

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	rights "github.com/openabstractions/abstraction-rights/go"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// A real enrolled caller can still enroll and Stop but cannot take a
// permission question from the person in this preview.
func TestAnEnrolledProgramCannotAnswerPermissionsOverIPC(t *testing.T) {
	options := gatedRuntime(t)
	bin := probeBinary(t)
	answererProgram := copyTestBinary(t, "oa-assistant")
	if result, _ := probeAs(t, bin, options, "model", "resolve", "hf:org/model@not/a/revision"); result.Outcome != "forbidden" {
		t.Fatalf("first use %+v", result)
	}
	pending := pendingFirstUse(t, options)
	if len(pending) != 1 {
		t.Fatalf("pending %+v", pending)
	}
	delegate(t, options, answererProgram, rights.MetaScopeApps, rights.MetaRuleLapse)
	ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
	defer cancel()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	operator, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	asker := rightsclient.Subject{Account: probeSelf().Account, Program: answererProgram}
	before, err := operator.ReadRuleContext(ctx, asker, asks.AnswerAction, rights.MetaScopeApps)
	if err != nil || before.Outcome.String() != "found" || before.Record == nil {
		t.Fatal(before, err)
	}
	if page := respondAs(t, answererProgram, options, "list"); page.Outcome != "page" || len(page.Records) != 0 {
		t.Fatalf("permission question was listed: %+v", page)
	}
	var waiting responderWaitView
	if err := json.Unmarshal(runHelper(t, answererProgram, options, "wait", "wait"), &waiting); err != nil || !slices.Equal(waiting.Outcomes, []string{"page", "page"}) || len(waiting.IDs) != 0 {
		t.Fatalf("enrolled wait: %+v %v", waiting, err)
	}
	for _, option := range []string{"allow", "refuse"} {
		checkPermissionAnswerRefusal(t, respondAs(t, answererProgram, options, "answer", pending[0].ID, option))
	}
	questions, err := machine.ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	read, err := questions.ReadAttributedQuestionContext(ctx, pending[0].ID)
	if err != nil || read.Question.Outcome != askclient.OperatorQuestionOutcomeFound || read.Question.AnsweredBy != nil || read.Question.Record == nil || read.Question.Record.Option != "" {
		t.Fatalf("responder changed the pending record: %+v %v", read, err)
	}
	answer, err := questions.AnswerQuestionIfPendingContext(ctx, pending[0].ID, "refuse")
	if err != nil || answer.Outcome != askclient.OperatorDecisionOutcomeAnswered {
		t.Fatalf("person's Refuse: %+v %v", answer, err)
	}
	checkPermissionAnswerRefusal(t, respondAs(t, answererProgram, options, "answer", pending[0].ID, "refuse"))
	after, err := operator.ReadRuleContext(ctx, asker, asks.AnswerAction, rights.MetaScopeApps)
	if err != nil || after.Record == nil || after.Record.Expires != before.Record.Expires || after.Revision != before.Revision {
		t.Fatalf("permission answers edited Rights: %+v %v", after, err)
	}
	target := rightsclient.Subject{Account: probeSelf().Account, Program: bin}
	if rule, err := operator.ReadRuleContext(ctx, target, host.ModelLookupAction, "hf"); err != nil || rule.Outcome.String() != "unknown" {
		t.Fatalf("permission appeared: %+v %v", rule, err)
	}
	stop, err := operator.StopAnswererContext(ctx, after.Revision, asker, true)
	if err != nil || stop.Outcome.String() != "applied" {
		t.Fatalf("stop %+v %v", stop, err)
	}
}

// RULING-2026-11-28-asks-answering-over-mcp over the runtime's IPC: a
// connector answers as the app that started it, read from the runtime's own
// process snapshot. Started here by the unsigned test binary, which names no
// publisher, Claude's helper answers nothing, even with an enrollment made
// for the helper alone.
func TestAConnectorWithAnUnprovenLauncherAnswersNothingOverIPC(t *testing.T) {
	options := gatedRuntime(t)
	bin := probeBinary(t)
	connector := copyTestBinary(t, "oa-claude-integration")
	if result, _ := probeAs(t, bin, options, "model", "resolve", "hf:org/model@not/a/revision"); result.Outcome != "forbidden" {
		t.Fatalf("first use %+v", result)
	}
	pending := pendingFirstUse(t, options)
	if len(pending) != 1 {
		t.Fatalf("pending %+v", pending)
	}
	delegateApps := func(program string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
		defer cancel()
		operator, err := client.NewVerified(options.endpoint, runtimeExpectation(t)).ResolveRightsOperator(ctx, local)
		if err != nil {
			t.Fatal(err)
		}
		policy, err := operator.ListPolicyContext(ctx, "", 1)
		if err != nil {
			t.Fatal(err)
		}
		rule := rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: probeSelf().Account, Program: program}, Action: asks.AnswerAction, Resource: rights.MetaScopeApps, Permit: true}
		if set, err := operator.SetRuleForContext(ctx, policy.Revision, rule, rights.MetaRuleLapse, "Let the assistant answer OpenAbstractions questions for you"); err != nil || set.Outcome.String() != "applied" {
			t.Fatalf("enrolling the helper alone: %+v %v", set, err)
		}
	}
	delegateApps(connector)
	if page := respondAs(t, connector, options, "list"); listsQuestion(page, pending[0].ID) {
		t.Fatalf("a connector with an unproven launcher was offered the question %+v", page)
	}
	if answer := respondAs(t, connector, options, "answer", pending[0].ID, "allow"); answer.Outcome == "answered" || answer.Effect == "applied" {
		t.Fatalf("a connector with an unproven launcher answered %+v", answer)
	}
}
