package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// setupChatFixture is the setup Book fixture with the runtime's real rights
// decision policy and provider registry: the local chat host is declared and
// bound, and the directory writes the setup chat rule through the runtime's
// rights, as runtime_applications.go wires it.
func setupChatFixture(t *testing.T) (*setupRequests, *applicationDirectory, *asks.Book, *runtimeRights) {
	t.Helper()
	q, d, book := setupBookFixture(t)
	policy, err := rightspolicy.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), []string{inference.ActionComplete})
	closePolicyAtCleanup(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	r := &runtimeRights{policy: policy, owner: setupTestAccount, operators: []string{filepath.Join(t.TempDir(), "openabstractions.exe")}}
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(err error) { t.Log(err) }}
	bindFixtureHostRights(t, p, r)
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	entry := iwire.HostEntry{Name: product.ModelHost, Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	if added := p.add(revision, newHostFile(entry, filepath.Join(t.TempDir(), "declarer.exe"))); added.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal(added)
	}
	d.setupChatGrant = r.grantSetupChat
	return q, d, book, r
}

// answerSetupRequest runs an OpenCode-style app's RequestSetup("code")
// through the presenter's read and started receipt, answers the question
// with option, and reports the completed step from a restarted runtime that
// holds the request in no memory.
func answerSetupRequest(t *testing.T, q *setupRequests, d *applicationDirectory, book *asks.Book, app rights.Subject, option string) (*setupRequests, applications.SetupPresenterReceipt, applications.SetupStepReport) {
	t.Helper()
	if got := q.request(context.Background(), d, app, "code"); got.Outcome != applications.SetupOutcomeAsked || q.pending == nil {
		t.Fatal(got)
	}
	request := *q.pending
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	q.read(ctx, d, rights.Subject{Account: setupTestAccount, Program: setupTestPanel}, request.ID, nil)
	facts := setupFrozenQuestion()
	facts.Targets, facts.Requester, facts.RequestUse = nil, request.Application, request.Use
	started := setupReport(q, d, applications.SetupPresenterReceipt{Outcome: applications.SetupReceiptOutcomeStarted, Key: setupReceiptKey(t), Request: request.ID, Facts: setupSlots(t, facts)})
	if started.Outcome != applications.OutcomePage || started.Question == "" {
		t.Fatal(started)
	}
	answerSetupQuestion(t, book, started.Question, option)
	check := q.factsCheck.Load()
	restarted := &setupRequests{receiptPath: q.receiptPath}
	restarted.factsCheck.Store(check)
	completed := applications.SetupPresenterReceipt{Outcome: applications.SetupReceiptOutcomeCompleted, Occurrence: started.Question}
	return restarted, completed, setupReport(restarted, d, completed)
}

// Ruling 2026-12-05 batch 2, item 6: the person's Set up answer to an app's
// code request writes one rule, inference.complete on the local chat host,
// for the subject the runtime verified at the request, set by the runtime
// with reason setup. A replayed completion writes nothing again, so an
// Undo stands.
func TestSetupAnswerGivesTheRequesterTheChatRule(t *testing.T) {
	q, d, book, r := setupChatFixture(t)
	app := rights.Subject{Account: setupTestAccount, Program: setupTestApp}
	resource := inference.ResourceHost(product.ModelHost)
	q, completed, got := answerSetupRequest(t, q, d, book, app, "setup")
	if got.Outcome != applications.OutcomePage || got.Question != "" {
		t.Fatal(got)
	}
	read := r.policy.ReadRule(app, inference.ActionComplete, resource)
	if read.Outcome != rights.RuleReadOutcomeFound || read.Record == nil || !read.Record.Rule.Permit || read.Record.Why != setupChatWhy || read.Record.SetBy != r.self() {
		t.Fatalf("the requester's rule: %+v", read)
	}
	if decided := r.policy.Decide(app, inference.ActionComplete, resource); decided.Outcome != rights.DecisionOutcomePermitted {
		t.Fatalf("the requester's chat: %+v", decided)
	}
	other := rights.Subject{Account: setupTestAccount, Program: setupTestOther}
	if read := r.policy.ReadRule(other, inference.ActionComplete, resource); read.Outcome != rights.RuleReadOutcomeUnknown {
		t.Fatalf("another app got a rule: %+v", read)
	}
	// Activity's Undo removes the rule; the same answer writes it no more.
	edit, err := r.policy.ChangeRuleContext(context.Background(), read.Revision, app, inference.ActionComplete, resource, rightspolicy.RuleEdit{By: rights.Subject{Account: setupTestAccount, Program: setupTestPanel}}, func() error { return nil })
	if err != nil || edit.Outcome != rights.PolicyEditOutcomeApplied {
		t.Fatal(edit, err)
	}
	if got := setupReport(q, d, completed); got.Outcome != applications.OutcomePage {
		t.Fatal(got)
	}
	if read := r.policy.ReadRule(app, inference.ActionComplete, resource); read.Outcome != rights.RuleReadOutcomeUnknown {
		t.Fatalf("a replayed completion wrote the rule again: %+v", read)
	}
}

// Not now writes nothing, and its completion is refused.
func TestNotNowGivesTheRequesterNoChatRule(t *testing.T) {
	q, d, book, r := setupChatFixture(t)
	app := rights.Subject{Account: setupTestAccount, Program: setupTestApp}
	_, _, got := answerSetupRequest(t, q, d, book, app, "not_now")
	if got.Outcome != applications.OutcomeConflict {
		t.Fatal(got)
	}
	if read := r.policy.ReadRule(app, inference.ActionComplete, inference.ResourceHost(product.ModelHost)); read.Outcome != rights.RuleReadOutcomeUnknown {
		t.Fatalf("Not now wrote a rule: %+v", read)
	}
}
