package main

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// starterFixture is a second application, "fixture", that serves
// session.end in the commit class over the real native gateway, Rights
// policy and receipt store. declared adds the starter-only declaration to
// its kept manifest; kept makes the caller a person-kept agent program.
// The caller holds the read and commit rules on the application. manage is
// the caller's application.manage on the directory.
func starterFixture(t *testing.T, declared, kept bool) (*applicationV3GatewayFixture, *atomic.Bool) {
	t.Helper()
	f, permission := agentOpenFixture(t, appmodel.CommandClassReveal, kept)
	if !kept {
		// The runtime always runs the person-answer owner that classifies
		// agents; this caller is a program it does not enroll.
		permission.a.keepAgentEnrollments(t.Context(), f.g.directory)
	}
	for _, action := range []string{"abstraction.facade/command.read", "abstraction.facade/command.commit"} {
		if err := permission.a.rights.policy.Set(f.subject, action, "app:fixture", true); err != nil {
			t.Fatal(err)
		}
	}
	// The caller's own image stands as the bound Panel for the operator
	// path; panel turns that admission on.
	program := testProgram(t)
	panel, err := openPanelImage(t.Context(), fileid.Self, program, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = panel.Close() })
	permission.a.rights.panels = panelRoster{images: []fileid.Handle{panel}, imagePaths: []string{program}}
	manage := new(atomic.Bool)
	manage.Store(true)
	decide := f.g.directory.decide
	f.g.directory.decide = func(ctx context.Context, s rwire.Subject, action, resource string) (bool, error) {
		if action == ActionApplicationManage {
			return manage.Load() && resource == "account", nil
		}
		return decide(ctx, s, action, resource)
	}
	f.manifest.Offers.Commands = append(f.manifest.Offers.Commands, appmodel.DeclaredCommand{Name: "session.end", Class: appmodel.CommandClassCommit})
	if declared {
		f.manifest.Requests = []registrationwire.RequestedPermission{starterRequest("abstraction.facade/command.commit", `{"command":"session.end","caller":"starter"}`)}
	}
	f.description.Kinds = append(f.description.Kinds, appmodel.Kind{Name: "session", Schema: `{}`, Fields: []appmodel.KindField{}})
	f.description.Commands = append(f.description.Commands, appmodel.CommandSpec{Name: "session.end", Class: appmodel.CommandClassCommit,
		Title: "End", InputSchema: `{}`, OutputSchema: `{}`, Targets: []string{}})
	return f, manage
}

func (f *applicationV3GatewayFixture) startedBy(program string) {
	f.s.bindMu.Lock()
	f.s.starter = program
	f.s.bindMu.Unlock()
}

func (f *applicationV3GatewayFixture) end(t *testing.T, n int) (appmodel.CommandOutcome, string) {
	t.Helper()
	result, err := f.c.Call(receiptKey(n, time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "session.end", Arguments: `{}`, ExpectedRevision: "r1"})
	if err != nil || result.Answer == nil || result.Answer.Result == nil {
		t.Fatalf("session.end answer: %+v %v", result, err)
	}
	return result.Answer.Result.Outcome, result.Answer.Result.Reason
}

// starterDescribes numbers the app_describe calls' outer keys.
var starterDescribes atomic.Int32

// listsEnd reports whether discovery shows session.end to the caller, and
// requires Commands and app_describe to agree.
func (f *applicationV3GatewayFixture) listsEnd(t *testing.T) bool {
	t.Helper()
	described, err := f.c.Call(receiptKey(int(starterDescribes.Add(1))+900, time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "app_describe", Arguments: `{}`})
	if err != nil || described.Answer == nil || described.Answer.Description == nil || described.Answer.Description.Description == nil {
		t.Fatalf("app_describe: %+v %v", described, err)
	}
	inDescription := slices.ContainsFunc(described.Answer.Description.Description.Commands, func(spec appmodel.CommandSpec) bool { return spec.Name == "session.end" })
	listed, err := f.c.Commands(appmodel.CommandsQuery{Application: "fixture", Instance: f.instance})
	if err != nil || listed.Answer == nil || listed.Answer.Outcome != appmodel.ReadingOutcomePage {
		t.Fatalf("commands listing: %+v %v", listed, err)
	}
	inListing := slices.ContainsFunc(listed.Answer.Commands, func(spec appmodel.CommandSpec) bool { return spec.Name == "session.end" })
	if inListing != inDescription {
		t.Fatalf("Commands lists session.end %v, app_describe %v", inListing, inDescription)
	}
	return inListing
}

// P17 on a second application: only the agent whose start receipt names the
// instance may call its starter-only command. Another agent holding the
// commit rule reads not_permitted with reason start_receipt and reaches
// nothing, as does an instance no agent started. Discovery lists the command
// to its starter alone.
func TestStarterCommandOnlyTheStarterAgentCalls(t *testing.T) {
	for _, tc := range []struct {
		name    string
		starter func(*applicationV3GatewayFixture) string
		allowed bool
	}{
		{"person started", func(*applicationV3GatewayFixture) string { return "" }, false},
		{"another agent started", func(*applicationV3GatewayFixture) string { return `C:\Agents\other-agent.exe` }, false},
		{"this agent started", func(f *applicationV3GatewayFixture) string { return f.subject.Program }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := starterFixture(t, true, true)
			f.startedBy(tc.starter(f))
			if listed := f.listsEnd(t); listed != tc.allowed {
				t.Fatalf("discovery lists the starter-only command: %v", listed)
			}
			outcome, reason := f.end(t, 140)
			if tc.allowed {
				if outcome != appmodel.CommandOutcomeApplied || f.effects.Load() != 1 {
					t.Fatalf("the starter could not call it: %s %s, delivered %d", outcome, reason, f.effects.Load())
				}
				return
			}
			if outcome != appmodel.CommandOutcomeNotPermitted || reason != "start_receipt" || f.effects.Load() != 0 {
				t.Fatalf("a non-starter reached the application: %s %s, delivered %d", outcome, reason, f.effects.Load())
			}
		})
	}
}

// The receipt narrows the rights rule and never stands in for it: the
// starter without the commit rule meets the class's ordinary decision and
// reaches nothing unanswered. A replay of an applied call rechecks the
// receipt.
func TestStarterCommandReceiptNeverStandsInForTheRule(t *testing.T) {
	f, _ := starterFixture(t, true, true)
	f.startedBy(f.subject.Program)
	key := receiptKey(141, time.Now())
	call := appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "session.end", Arguments: `{}`, ExpectedRevision: "r1"}
	result, err := f.c.Call(key, call)
	if err != nil || result.Answer == nil || result.Answer.Result.Outcome != appmodel.CommandOutcomeApplied || f.effects.Load() != 1 {
		t.Fatalf("starter call: %+v %v", result, err)
	}
	f.startedBy(`C:\Agents\other-agent.exe`)
	replay, err := f.c.Call(key, call)
	if err != nil || replay.Answer == nil || replay.Answer.Result.Outcome != appmodel.CommandOutcomeNotPermitted || f.effects.Load() != 1 {
		t.Fatalf("a replay outlived the receipt: %+v %v", replay, err)
	}
	f.startedBy(f.subject.Program)
	if err := f.g.policy.policy.Revoke(f.subject, "abstraction.facade/command.commit", "app:fixture"); err != nil {
		t.Fatal(err)
	}
	unruled, err := f.client(2*time.Second).Call(receiptKey(142, time.Now()), call)
	if err == nil && unruled.Answer != nil && unruled.Answer.Result != nil && unruled.Answer.Result.Outcome == appmodel.CommandOutcomeApplied || f.effects.Load() != 1 {
		t.Fatalf("the receipt stood in for the commit rule: %+v %v, delivered %d", unruled, err, f.effects.Load())
	}
}

// The person stops any OA-started instance from the Panel: the bound Panel,
// which is no agent and holds application.manage, calls the starter-only
// command without a receipt, and discovery lists it to the Panel. Another
// program holding application.manage, and the Panel without it, read
// not_permitted; an agent's application.manage never lifts the receipt.
func TestStarterCommandOperatorCallsWithoutReceipt(t *testing.T) {
	f, manage := starterFixture(t, true, false)
	f.startedBy(`C:\Agents\other-agent.exe`)
	if !f.listsEnd(t) {
		t.Fatal("discovery hides the starter-only command from the operator")
	}
	if outcome, reason := f.end(t, 143); outcome != appmodel.CommandOutcomeApplied || f.effects.Load() != 1 {
		t.Fatalf("the operator could not call it: %s %s", outcome, reason)
	}
	// A program holding application.manage that is no Panel, such as the
	// command-line tool an agent runs in a shell, is no operator.
	roster := f.g.policy.panels
	f.g.policy.panels = panelRoster{}
	if f.listsEnd(t) {
		t.Fatal("discovery lists the starter-only command to a program that is no Panel")
	}
	if outcome, reason := f.end(t, 147); outcome != appmodel.CommandOutcomeNotPermitted || reason != "start_receipt" || f.effects.Load() != 1 {
		t.Fatalf("a program that is no Panel called it: %s %s", outcome, reason)
	}
	f.g.policy.panels = roster
	manage.Store(false)
	if f.listsEnd(t) {
		t.Fatal("discovery lists the starter-only command to a program without application.manage")
	}
	if outcome, reason := f.end(t, 144); outcome != appmodel.CommandOutcomeNotPermitted || reason != "start_receipt" || f.effects.Load() != 1 {
		t.Fatalf("a program without application.manage called it: %s %s", outcome, reason)
	}

	agent, _ := starterFixture(t, true, true)
	agent.startedBy(`C:\Agents\other-agent.exe`)
	if agent.listsEnd(t) {
		t.Fatal("discovery lists the starter-only command to an agent holding application.manage")
	}
	if outcome, reason := agent.end(t, 145); outcome != appmodel.CommandOutcomeNotPermitted || reason != "start_receipt" || agent.effects.Load() != 0 {
		t.Fatalf("application.manage lifted the receipt for an agent: %s %s", outcome, reason)
	}
}

// Without the declaration the same command is an ordinary commit: an agent
// holding the commit rule calls it on an instance another agent started.
func TestStarterCommandUndeclaredIsOrdinaryCommit(t *testing.T) {
	f, _ := starterFixture(t, false, true)
	f.startedBy(`C:\Agents\other-agent.exe`)
	if !f.listsEnd(t) {
		t.Fatal("discovery hides an ordinary command")
	}
	if outcome, reason := f.end(t, 146); outcome != appmodel.CommandOutcomeApplied || f.effects.Load() != 1 {
		t.Fatalf("an ordinary commit was refused: %s %s", outcome, reason)
	}
}

// sentByPerson records the by_person member of each session.end tools/call's
// _meta["org.openabstractions/appmodel"] (ruling 2026-11-27): "absent",
// "true" or "false". The Invocation itself must decode as the 0.8.0 record.
func (f *applicationV3GatewayFixture) sentByPerson(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	f.mu.Lock()
	previous := f.answer
	f.answer = func(name string, arguments json.RawMessage) []byte {
		if name == "session.end" {
			if _, err := appmodel.DecodeInvocation(arguments); err != nil {
				mu.Lock()
				seen = append(seen, "undecodable")
				mu.Unlock()
			}
		}
		if previous != nil {
			return previous(name, arguments)
		}
		return nil
	}
	f.observe = func(name string, meta json.RawMessage) {
		if name != "session.end" {
			return
		}
		var m struct {
			Model struct {
				ByPerson *bool `json:"by_person"`
			} `json:"org.openabstractions/appmodel"`
		}
		mark := "absent"
		if len(meta) > 0 && json.Unmarshal(meta, &m) == nil && m.Model.ByPerson != nil {
			mark = strconv.FormatBool(*m.Model.ByPerson)
		}
		mu.Lock()
		seen = append(seen, mark)
		mu.Unlock()
	}
	f.mu.Unlock()
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// Only the gateway marks the person's call (ruling 2026-11-26, person call
// marker): the bound Panel's call on the operator path carries by_person to
// an instance whose description lists the extension, and to no other
// instance. An agent's call, its starter's included, never carries it, and
// no member of GatewayCall or of a command's arguments sets it.
func TestStarterCommandMarksOnlyThePersonsCall(t *testing.T) {
	for _, tc := range []struct {
		name     string
		operator bool
		declares bool
		want     string
	}{
		{"panel to a declaring instance", true, true, "true"},
		{"panel to an instance that does not ask", true, false, "absent"},
		{"starter agent to a declaring instance", false, true, "absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := starterFixture(t, true, !tc.operator)
			if tc.operator {
				f.startedBy(`C:\Agents\other-agent.exe`)
			} else {
				f.startedBy(f.subject.Program)
			}
			if tc.declares {
				f.description.Extensions = append(f.description.Extensions, "by_person")
			}
			// The command's input schema admits any member; a caller's
			// by_person stays inside arguments.
			f.description.Commands[len(f.description.Commands)-1].InputSchema = `{"type":"object"}`
			seen := f.sentByPerson(t)
			result, err := f.c.Call(receiptKey(150, time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "session.end", Arguments: `{"by_person":true}`, ExpectedRevision: "r1"})
			if err != nil || result.Answer == nil || result.Answer.Result == nil || result.Answer.Result.Outcome != appmodel.CommandOutcomeApplied {
				t.Fatalf("session.end: %+v %v", result, err)
			}
			if got := seen(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("by_person sent %v, want %s", got, tc.want)
			}
		})
	}
}
