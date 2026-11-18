package main

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	resclient "github.com/openabstractions/abstraction-resource/go/client"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	routerservice "github.com/openabstractions/abstraction-router/go/service"

	rwire "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// The person's Free memory on a model OA's model host holds asks the model host's own lease of that model, labelled
// with the model, to yield with reason person:unload. The answer carries
// the bytes freed, and the next Unload reads not_loaded. Another app's lease
// with the same label stays. Past the caller's wait the answer is
// unloading and the request stands. A host OA does not run answers
// unsupported.
func TestFreeMemoryAsksOnlyTheModelHostsLeaseOfThatModel(t *testing.T) {
	in := newAskerFixture(120 * askersGiB)
	book := askerBook(t, in)
	modelHost, other := askerSubject("modelhostd"), askerSubject("otherapp")
	panel := askerSubject("panel")
	residents := callerResidents(book, panel, true, modelHost.Program)
	acquire := func(who resourceservice.Subject, amount int64, model string) string {
		t.Helper()
		got := book.Acquire(context.Background(), who, fixturePeer(), instrument.Card0, amount, 0)
		if got.Outcome != rwire.AcquireOutcomeAcquired {
			t.Fatal(got.Outcome)
		}
		book.Label(who, got.Lease.ID, model)
		return got.Lease.ID
	}
	held := acquire(modelHost, 40*askersGiB, "qwen")
	acquire(modelHost, 10*askersGiB, "llama")
	theirs := acquire(other, 20*askersGiB, "qwen")
	in.occupyAs(modelHost, 50*askersGiB)
	in.occupyAs(other, 20*askersGiB)

	if !residents.Unloadable(modelHostName) || residents.Unloadable("lmstudio") {
		t.Fatal("unloadable names the wrong hosts")
	}
	if got := residents.Unload(context.Background(), &identity.Peer{}, "lmstudio", "qwen"); got.Outcome != routerwire.ResidentOutcomeUnsupported {
		t.Fatalf("a stock server's unload read %s", got.Outcome)
	}
	// The model host answers its request as modelhostd's holder does: it
	// lets the model's bytes go, then says yielded.
	answered := make(chan rwire.YieldRequest, 1)
	go func() {
		page, err := book.Observe(context.Background(), modelHost, "", 10000)
		if err != nil || len(page.Requests) != 1 {
			close(answered)
			return
		}
		in.occupy(modelHost.Program, 10*askersGiB)
		book.Answer(modelHost, page.Requests[0].ID, rwire.YieldAnswerYielded, "")
		answered <- page.Requests[0]
	}()
	got := residents.Unload(context.Background(), &identity.Peer{}, modelHostName, "qwen")
	request := <-answered
	if request.Lease != held || request.Reason != resclient.UnloadReason(true, panel.Program) {
		t.Fatalf("the model host was asked %+v", request)
	}
	if got.Outcome != routerwire.ResidentOutcomeUnloaded || got.Freed != 40*askersGiB {
		t.Fatalf("Free memory read %+v", got)
	}
	kept := false
	for _, live := range book.Leases() {
		kept = kept || live.ID == theirs
		if live.ID == held {
			t.Fatal("the unloaded model's lease stayed")
		}
	}
	if !kept {
		t.Fatal("the other app's lease went with the model host's")
	}
	if got := residents.Unload(context.Background(), &identity.Peer{}, modelHostName, "qwen"); got.Outcome != routerwire.ResidentOutcomeNotLoaded {
		t.Fatalf("Free memory after the unload read %s", got.Outcome)
	}
	// The caller stops waiting before the model host answers.
	waited, stop := context.WithCancel(context.Background())
	stop()
	if got := residents.Unload(waited, &identity.Peer{}, modelHostName, "llama"); got.Outcome != routerwire.ResidentOutcomeUnloading {
		t.Fatalf("an unload past the caller's wait read %s", got.Outcome)
	}
	if page, err := book.Observe(context.Background(), modelHost, "", 10000); err != nil || len(page.Requests) != 1 {
		t.Fatalf("the request past the caller's wait did not stand: %+v, %v", page.Requests, err)
	}
}

// callerResidents serves residents@1 over book for one caller, the person
// or an app, whose model host runs hosts.
func callerResidents(book *resourceservice.Book, caller resourceservice.Subject, person bool, hosts ...string) *runtimeResidents {
	return &runtimeResidents{book: book, modelHosts: func() []string { return hosts },
		person:  func(context.Context, *identity.Peer) bool { return person },
		subject: func(*identity.Peer) (resourceservice.Subject, error) { return caller, nil }}
}

// The console image's Unload of a model whose app the person keeps asks
// nothing and reads forbidden, "Use the OpenAbstractions Panel for this.",
// until operatorRoute asks the person; the Panel window's Unload of the
// same model passes the switch and asks the model host in the Panel's name
// with the person's cause.
func TestFreeMemoryPastTheKeepSwitchIsThePanelWindowsAlone(t *testing.T) {
	in := newAskerFixture(120 * askersGiB)
	modelHost := askerSubject("modelhostd")
	table := resourceservice.NewTable(in, nil, time.Nanosecond)
	book, err := resourceservice.OpenBook(resourceservice.BookOptions{
		Table: table, Settle: 3 * time.Second, Hold: permitFixtureHold,
		Yield: func(_ context.Context, program string) error {
			if program == modelHost.Program {
				return errors.New("the person keeps this app's memory")
			}
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	held := book.Acquire(context.Background(), modelHost, fixturePeer(), instrument.Card0, 40*askersGiB, 0)
	if held.Outcome != rwire.AcquireOutcomeAcquired {
		t.Fatal(held.Outcome)
	}
	book.Label(modelHost, held.Lease.ID, "qwen")
	console := askerSubject("openabstractions")
	got := callerResidents(book, console, false, modelHost.Program).Unload(context.Background(), &identity.Peer{}, modelHostName, "qwen")
	if got.Outcome != routerwire.ResidentOutcomeForbidden || got.Reason != usePanel {
		t.Fatalf("the console's Free memory on a kept app read %+v", got)
	}
	waited, stop := context.WithCancel(context.Background())
	stop()
	panel := askerSubject("panel")
	if got := callerResidents(book, panel, true, modelHost.Program).Unload(waited, &identity.Peer{}, modelHostName, "qwen"); got.Outcome != routerwire.ResidentOutcomeUnloading {
		t.Fatalf("the person's Free memory on a kept app read %+v", got)
	}
	page, err := book.Observe(context.Background(), modelHost, "", 10000)
	if err != nil || len(page.Requests) != 1 || page.Requests[0].Reason != resclient.UnloadReason(true, panel.Program) {
		t.Fatalf("the kept model host was asked %+v, %v", page.Requests, err)
	}
}

// Every operator program but the question presenter holds Free memory and
// Load by installation on the service itself, which names no host, so a
// start writes the rule before any host serves.
func TestOperatorsHoldFreeMemoryByInstallation(t *testing.T) {
	want := []installationRule{{routerservice.ActionResidentLoad, routerservice.ResourceResidents}, {routerservice.ActionResidentUnload, routerservice.ResourceResidents}}
	o := host.Options{RouterResidents: &runtimeResidents{}}
	rules := installationRules(o, nil)
	for _, rule := range want {
		if !slices.Contains(rules, rule) {
			t.Fatalf("installation rules lack %s on %s: %+v", rule.Action, rule.Resource, rules)
		}
	}
	r := testRights(t, t.TempDir())
	if err := r.install(append(runtimeComposedActions(o), routerservice.ActionResidentLoad, routerservice.ActionResidentUnload), rules); err != nil {
		t.Fatal(err)
	}
	for _, program := range r.operators {
		for _, rule := range want {
			read := r.policy.ReadRule(rightswire.Subject{Account: r.owner, Program: program}, rule.Action, rule.Resource)
			if read.Outcome != rightswire.RuleReadOutcomeFound || !read.Record.Rule.Permit || read.Record.Why != installationWhy {
				t.Fatalf("%s rule %s on %s: %+v", program, rule.Action, rule.Resource, read)
			}
		}
	}
	app := rightswire.Subject{Account: r.owner, Program: `C:\apps\other.exe`}
	if read := r.policy.ReadRule(app, routerservice.ActionResidentUnload, routerservice.ResourceResidents); read.Outcome == rightswire.RuleReadOutcomeFound {
		t.Fatalf("an app holds Free memory without its question: %+v", read)
	}
	for _, rule := range installationRules(host.Options{}, nil) {
		if presenterWithheld[rule.Action] {
			t.Fatalf("a runtime without residents@1 installs %s", rule.Action)
		}
	}
}

// The Panel's Free memory is decided by its installed rule and raises no
// question; the same call from another program raises one first-use
// question, and an identical second call joins it. Both run the runtime's own decision and question path.
func TestPanelFreeMemoryAsksNothingAndAnAppsAsksOnce(t *testing.T) {
	r := testRights(t, t.TempDir())
	defer r.close()
	o := host.Options{RouterResidents: &runtimeResidents{}}
	if err := r.install(append(runtimeComposedActions(o), routerservice.ActionResidentLoad, routerservice.ActionResidentUnload), installationRules(o, nil)); err != nil {
		t.Fatal(err)
	}
	book, err := asks.LoadApplicationBook(filepath.Join(t.TempDir(), "application.json"))
	if err != nil {
		t.Fatal(err)
	}
	a := &runtimeAsks{book: book, rights: r, report: func(err error) { t.Error(err) }, scope: "asks-owner-program@1:runtime", display: "runtime"}
	r.firstUse, r.awaitQuestions, r.pendingQuestions = a.admitFirstUse, a.awaitQuestions, a.pendingQuestions
	pending := func() int {
		t.Helper()
		records, _, err := book.ApplicationHistory()
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, q := range records {
			if q.Pending() {
				n++
			}
		}
		return n
	}
	decide := func(program string) (rightswire.Decision, string) {
		return r.decideAskingForQuestion(context.Background(), rightswire.Subject{Account: r.owner, Program: program}, nil, routerservice.ActionResidentUnload, routerservice.ResourceResidents)
	}
	panel := r.operators[1]
	if decision, question := decide(panel); decision.Outcome != rightswire.DecisionOutcomePermitted || question != "" || pending() != 0 {
		t.Fatalf("the Panel's Free memory: %s, question %q, %d pending", decision.Outcome, question, pending())
	}
	app := filepath.Join(t.TempDir(), "agent.exe")
	decision, question := decide(app)
	if decision.Outcome == rightswire.DecisionOutcomePermitted || question == "" || pending() != 1 {
		t.Fatalf("an app's Free memory: %s, question %q, %d pending", decision.Outcome, question, pending())
	}
	if _, again := decide(app); again != question || pending() != 1 {
		t.Fatalf("a repeated call asked %q beside %q, %d pending", again, question, pending())
	}
}

// Each rule of a start's installation batch is written on its own: a rule
// the policy refuses logs its cause and the others stand. A host: rule the start cannot bind is such a
// rule.
func TestARefusedInstallationRuleLeavesTheOthersStanding(t *testing.T) {
	r := testRights(t, t.TempDir())
	defer r.close()
	o := host.Options{RouterResidents: &runtimeResidents{}}
	refused := installationRule{routerservice.ActionResidentUnload, "host:modelhost"}
	rules := append(installationRules(o, nil), refused)
	if err := r.install(append(runtimeComposedActions(o), routerservice.ActionResidentLoad, routerservice.ActionResidentUnload), rules); err != nil {
		t.Fatalf("one refused rule failed the start: %v", err)
	}
	panel := rightswire.Subject{Account: r.owner, Program: r.operators[1]}
	if read := r.policy.ReadRule(panel, routerservice.ActionResidentUnload, routerservice.ResourceResidents); read.Outcome != rightswire.RuleReadOutcomeFound {
		t.Fatalf("the other rules did not stand: %+v", read)
	}
	if read := r.policy.ReadRule(panel, refused.Action, refused.Resource); read.Outcome == rightswire.RuleReadOutcomeFound {
		t.Fatalf("the refused rule was written: %+v", read)
	}
}
