package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// downloadsBundle runs grant --for downloads for program as the command
// line and returns its reply.
func (g *changeGate) downloadsBundle(t *testing.T, program string, wait string) (bundleReply, error) {
	t.Helper()
	var out, diagnostics bytes.Buffer
	err := rightsCommand([]string{"grant", "--for", "downloads", "--program", program, "--wait", wait, "--endpoint", g.options.endpoint, "--json"}, &out, &diagnostics)
	var reply bundleReply
	if json.Unmarshal(out.Bytes(), &reply) != nil {
		t.Fatalf("bundle reply: %v %s%s", err, out.String(), diagnostics.String())
	}
	return reply, err
}

func (g *changeGate) pendingChangeQuestions(t *testing.T) int {
	t.Helper()
	g.panel.Store(true)
	defer g.panel.Store(false)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	operator, err := client.New(g.options.endpoint).ResolveAsksOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	records, err := operator.ListAllQuestionsContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, record := range records {
		if record.Key == "rights.change" && record.Option == "" {
			n++
		}
	}
	return n
}

func (g *changeGate) bundleMembers(t *testing.T, program string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, target := range [][2]string{{host.JobSubmitAction, host.JobKindResource("download")}, {host.ModelLookupAction, "hf"}, {host.ModelLookupAction, "ollama"}} {
		read, err := g.rights(t, "read", "--program", program, "--action", target[0], "--resource", target[1])
		if err != nil && read.Outcome != "unknown" {
			t.Fatalf("read %v: %v %+v", target, err, read)
		}
		found[target[0]+" "+target[1]] = read.Outcome
	}
	return found
}

func allOutcomes(found map[string]string, want string) bool {
	for _, outcome := range found {
		if outcome != want {
			return false
		}
	}
	return true
}

// One command that needs several permissions raises exactly one question;
// Allow writes every member with one Activity line whose Undo covers each.
func TestCommandLineBundleAsksOneQuestion(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	pending, err := g.downloadsBundle(t, bin, "0s")
	if exitCode(err) != exitWaiting || pending.Outcome != "pending" || pending.Request == "" {
		t.Fatalf("the bundle did not wait for the person: %v %+v", err, pending)
	}
	if n := g.pendingChangeQuestions(t); n != 1 {
		t.Fatalf("one command raised %d questions", n)
	}
	question := g.question(t, pending.Request)
	want := "Let " + testLauncherWords + " give openabstractions-probe permission to find models on Hugging Face and \u201collama\u201d? "
	if !strings.HasPrefix(question.Text, want) {
		t.Fatalf("the person's question: %q", question.Text)
	}
	if found := g.bundleMembers(t, bin); !allOutcomes(found, "unknown") {
		t.Fatalf("a pending bundle wrote rules: %v", found)
	}
	if decision := g.asPanel(t, pending.Request, "allow"); decision.Outcome != askclient.OperatorDecisionOutcomeAnswered {
		t.Fatalf("Allow: %+v", decision)
	}
	var follow, diagnostics bytes.Buffer
	if err := rightsCommand([]string{"requests", "--follow", pending.Request, "--wait", testWaitFlag(t), "--endpoint", g.options.endpoint}, &follow, &diagnostics); err != nil {
		t.Fatalf("follow: %v %s", err, diagnostics.String())
	}
	// The download job is already permitted by a default, so the question
	// left it out and Allow wrote the two lookups.
	if found := g.bundleMembers(t, bin); found[host.ModelLookupAction+" hf"] != "found" || found[host.ModelLookupAction+" ollama"] != "found" {
		t.Fatalf("Allow did not write every member: %v", found)
	}
	lines := g.activity(t, 1)
	if len(lines) != 1 || lines[0]["change"] != "give openabstractions-probe permission to find models on Hugging Face and \u201collama\u201d" {
		t.Fatalf("the Activity line: %+v", lines)
	}
	var undo changeUndo
	if err := json.Unmarshal([]byte(lines[0]["undo"]), &undo); err != nil || len(undo.Members) != 2 || len(undo.Changes) != 0 {
		t.Fatalf("the set's Undo: %v %+v", err, undo)
	}
	for _, member := range undo.Members {
		if member.After == nil || !member.After.Present || member.After.SetAt == "" || len(member.Changes) != 1 || member.Changes[0].Rule == nil || member.Changes[0].Rule.Action != member.After.Action {
			t.Fatalf("a member's Undo: %+v", member)
		}
	}
}

// A second run after Allow asks nothing and writes no Activity line.
func TestBundleRerunAfterAllowAsksNothing(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	pending, _ := g.downloadsBundle(t, bin, "0s")
	g.asPanel(t, pending.Request, "allow")
	var follow, diagnostics bytes.Buffer
	if err := rightsCommand([]string{"requests", "--follow", pending.Request, "--wait", testWaitFlag(t), "--endpoint", g.options.endpoint}, &follow, &diagnostics); err != nil {
		t.Fatalf("follow: %v", err)
	}
	again, err := g.downloadsBundle(t, bin, "0s")
	if err != nil || again.Outcome != "applied" || g.pendingChangeQuestions(t) != 0 {
		t.Fatalf("a second run asked again: %v %+v", err, again)
	}
	if lines := g.activity(t, 2); len(lines) != 1 {
		t.Fatalf("a second run wrote Activity: %+v", lines)
	}
}

// Not now writes none and starts no pause: the next run asks again.
func TestBundleNotNowWritesNone(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	pending, _ := g.downloadsBundle(t, bin, "0s")
	g.asPanel(t, pending.Request, "not_now")
	var follow, diagnostics bytes.Buffer
	err := rightsCommand([]string{"requests", "--follow", pending.Request, "--wait", testWaitFlag(t), "--endpoint", g.options.endpoint}, &follow, &diagnostics)
	if exitCode(err) != exitRefusedCall || !strings.Contains(follow.String(), "refused") {
		t.Fatalf("Not now: %v %s", err, follow.String())
	}
	if found := g.bundleMembers(t, bin); !allOutcomes(found, "unknown") {
		t.Fatalf("Not now wrote rules: %v", found)
	}
	again, err := g.downloadsBundle(t, bin, "0s")
	if exitCode(err) != exitWaiting || again.Request == "" || again.Request == pending.Request {
		t.Fatalf("the next run did not ask again: %v %+v", err, again)
	}
}

// A saved key the person does not hold refuses the set before any question.
func TestBundleWithUnknownSavedKeyAsksNothing(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	var out, diagnostics bytes.Buffer
	err := rightsCommand([]string{"grant", "--for", "downloads", "--program", bin, "--credential", "nosuchkey", "--wait", "0s", "--endpoint", g.options.endpoint, "--json"}, &out, &diagnostics)
	if exitCode(err) != exitRefusedCall || !strings.Contains(out.String(), `"outcome":"invalid"`) || g.pendingChangeQuestions(t) != 0 {
		t.Fatalf("a set naming an unknown saved key was asked: %v %s", err, out.String())
	}
	if found := g.bundleMembers(t, bin); !allOutcomes(found, "unknown") {
		t.Fatalf("a refused set wrote rules: %v", found)
	}
}

// An earlier command line sends one set_rule request per permission; the
// runtime still asks for and writes each.
func TestOldClientPerRuleGrantStillWorks(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	pending, err := g.rights(t, "grant", "--program", bin, "--action", host.ModelLookupAction, "--resource", "hf", "--wait", "0s")
	if exitCode(err) != exitWaiting || pending.Request == "" {
		t.Fatalf("a single grant: %v %+v", err, pending)
	}
	g.asPanel(t, pending.Request, "allow")
	var follow, diagnostics bytes.Buffer
	if err := rightsCommand([]string{"requests", "--follow", pending.Request, "--wait", testWaitFlag(t), "--endpoint", g.options.endpoint}, &follow, &diagnostics); err != nil {
		t.Fatalf("follow: %v", err)
	}
	if found := g.bundleMembers(t, bin); found[host.ModelLookupAction+" hf"] != "found" {
		t.Fatalf("the single grant was not written: %v", found)
	}
}

// oldRuntimeOperator answers as a runtime before RequestSetRules.
type oldRuntimeOperator struct {
	sets    []rightswire.SetRulesChange
	changes []rightswire.PolicyChange
}

func (o *oldRuntimeOperator) RequestSetRulesContext(_ context.Context, set rightswire.SetRulesChange, _ int64) (rightswire.SetRulesRequest, error) {
	o.sets = append(o.sets, set)
	return rightswire.SetRulesRequest{}, &rightswire.ServiceError{Code: rightswire.ServiceErrorCodeUnknownMethod}
}

func (o *oldRuntimeOperator) RequestChangeContext(_ context.Context, change rightswire.PolicyChange, _ int64) (rightswire.ChangeRequestState, error) {
	o.changes = append(o.changes, change)
	return rightswire.ChangeRequestState{}, &rightswire.ServiceError{Code: rightswire.ServiceErrorCodeUnknownMethod}
}

func (o *oldRuntimeOperator) ObserveChangeRequestContext(context.Context, string, int64) (rightswire.ChangeRequestState, error) {
	return rightswire.ChangeRequestState{}, &rightswire.ServiceError{Code: rightswire.ServiceErrorCodeUnknownMethod}
}

// Against a runtime without RequestSetRules the command says
// OpenAbstractions needs an update, writes nothing and sends no request per
// rule.
func TestGrantForAgainstOldRuntimeReportsUpdate(t *testing.T) {
	operator := &oldRuntimeOperator{}
	var out bytes.Buffer
	subject := rightswire.Subject{Account: "a", Program: `C:\apps\chat.exe`}
	rules := []grants.Rule{{Action: host.ModelLookupAction, Resource: "hf"}, {Action: host.ModelLookupAction, Resource: "ollama"}}
	err := requestBundle(operator, "rights grant --for downloads", "downloads", subject, rules, "", "", 0, 0, 0, false, &out)
	if err == nil || !strings.Contains(err.Error(), "OpenAbstractions needs an update to ask for these permissions in one question; nothing changed") {
		t.Fatalf("the command's report: %v", err)
	}
	if len(operator.sets) != 1 || len(operator.sets[0].Rules) != 2 || len(operator.changes) != 0 {
		t.Fatalf("the command fell back to other requests: %+v %+v", operator.sets, operator.changes)
	}
}

// A pending set and a pending set_rule from one program: ListChangeRequests
// holds the set_rule alone, every kind a published one, and
// ListSetRulesRequests holds the set with its permits.
func TestListChangeRequestsLeavesSetsOut(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	set, _ := g.downloadsBundle(t, bin, "0s")
	single, err := g.rights(t, "grant", "--program", bin, "--action", host.ModelLookupAction, "--resource", "hf", "--wait", "0s")
	if set.Request == "" || exitCode(err) != exitWaiting || single.Request == "" {
		t.Fatalf("two pending requests: %+v %v %+v", set, err, single)
	}
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	operator, err := client.New(g.options.endpoint).ResolveRightsOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	page, err := operator.ListChangeRequestsContext(ctx)
	if err != nil || len(page.Requests) != 1 || page.Requests[0].ID != single.Request {
		t.Fatalf("the change page: %v %+v", err, page)
	}
	for _, state := range page.Requests {
		if state.Change == nil || state.Change.Kind > rightswire.ChangeKindDeclaration {
			t.Fatalf("an unpublished change on the page: %+v", state)
		}
	}
	sets, err := operator.ListSetRulesRequestsContext(ctx)
	if err != nil || len(sets.Requests) != 1 || sets.Requests[0].State.ID != set.Request || sets.Requests[0].Change == nil || len(sets.Requests[0].Change.Rules) != 2 {
		t.Fatalf("the set page: %v %+v", err, sets)
	}
}

// ObserveChangeRequest follows a set request and reads it with no change.
func TestObserveSetRequestShowsNoChange(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	set, _ := g.downloadsBundle(t, bin, "0s")
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	operator, err := client.New(g.options.endpoint).ResolveRightsOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	state, err := operator.ObserveChangeRequestContext(ctx, set.Request, 0)
	if err != nil || state.Outcome != rightswire.ChangeRequestOutcomePending || state.ID != set.Request || state.Change != nil {
		t.Fatalf("the set's state: %v %+v", err, state)
	}
}

// A member the service cannot word refuses the whole set as invalid, also
// for an exempt caller whose change asks nobody.
func TestUnwordedMemberRefusesTheSet(t *testing.T) {
	g := startChangeGate(t, 0)
	bin := probeBinary(t)
	g.elevated.Store(true)
	const unworded = "vendor.example/unworded"
	if reply, err := g.rights(t, "register-action", "--action", unworded, "--wait", "0s"); err != nil || reply.Outcome != "applied" {
		t.Fatalf("register the action: %v %+v", err, reply)
	}
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	operator, err := client.New(g.options.endpoint).ResolveRightsOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	subject := rightswire.Subject{Account: probeSelf().Account, Program: bin}
	change := rightswire.SetRulesChange{Rules: []rightswire.PolicyRule{
		{Subject: subject, Action: host.ModelLookupAction, Resource: "hf", Permit: true},
		{Subject: subject, Action: unworded, Resource: "account", Permit: true},
	}}
	reply, err := operator.RequestSetRulesContext(ctx, change, 0)
	if state := reply.State; err != nil || state.Outcome != rightswire.ChangeRequestOutcomeInvalid {
		t.Fatalf("a set with an unworded member: %v %+v", err, state)
	}
	if found := g.bundleMembers(t, bin); found[host.ModelLookupAction+" hf"] != "unknown" {
		t.Fatalf("a refused set wrote rules: %v", found)
	}
}
