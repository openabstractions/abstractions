//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const panelReadAction = "abstraction.facade/command.read"

// panelPageFixture is the native gateway serving application "fixture" to
// the person's bound Panel, whose only rules on it are the ones registration
// writes. dispatched counts the page reads that reached the application.
func panelPageFixture(t *testing.T) (f *applicationV3GatewayFixture, dispatched *atomic.Int32) {
	t.Helper()
	f, _ = starterFixture(t, false, false)
	policy := f.g.policy.policy
	for _, action := range []string{panelReadAction, "abstraction.facade/command.commit"} {
		if err := policy.Revoke(f.subject, action, "app:fixture"); err != nil {
			t.Fatal(err)
		}
	}
	if err := policy.RegisterAction(ActionApplicationRead); err != nil {
		t.Fatal(err)
	}
	f.g.policy.operators = []string{f.subject.Program}
	if err := os.WriteFile(f.g.policy.marker, []byte(`{"profile":"`+defaultsMarkerProfile+`","applied":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.g.policy.permitOperatorsOnRegistration(t.Context(), func(err error) { t.Fatal(err) })("fixture")
	if got := f.g.policy.decide(t.Context(), f.subject, ActionApplicationRead, "app:fixture").Outcome; got != rwire.DecisionOutcomePermitted {
		t.Fatalf("registration's application.read: %s", got)
	}
	if got := f.g.policy.decide(t.Context(), f.subject, panelReadAction, "app:fixture").Outcome; got != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("command.read before the page opens: %s", got)
	}
	dispatched = new(atomic.Int32)
	ref := appmodel.ContextRef{Instance: f.instance, Context: "view", Epoch: "e1"}
	f.mu.Lock()
	f.observe = func(string, json.RawMessage) { dispatched.Add(1) }
	f.answer = func(name string, _ json.RawMessage) []byte {
		var raw []byte
		switch name {
		case "app_read":
			raw, _ = appmodel.ToJSON(&appmodel.ContextSnapshot{Outcome: appmodel.ReadingOutcomePage, Context: ref, Revision: "r1", Entities: []appmodel.Entity{}})
		case "app_changes":
			raw, _ = appmodel.ToJSON(&appmodel.ChangeBatch{Outcome: appmodel.ReadingOutcomePage, Context: ref, Revision: "r1", Changes: []appmodel.Change{}})
		}
		return raw
	}
	f.mu.Unlock()
	return f, dispatched
}

var panelPageKeys atomic.Int32

// page makes the app page's three reads, each with quiet as its
// require_read_permit, then lists the commands, and returns the four
// answers' outcomes.
func (f *applicationV3GatewayFixture) page(t *testing.T, quiet bool) (out [4]appmodel.ReadingOutcome) {
	t.Helper()
	ref := appmodel.ContextRef{Instance: f.instance, Context: "view", Epoch: "e1"}
	for i, call := range []appmodel.GatewayCall{
		{Tool: "app_contexts", Arguments: `{}`},
		{Tool: "app_read", Arguments: string(appmodel.EncodeReadRequest(&appmodel.ReadRequest{Context: ref, Entities: []string{}, Limit: 16}))},
		{Tool: "app_changes", Arguments: string(appmodel.EncodeChangesRequest(&appmodel.ChangesRequest{Context: ref, AfterRevision: "r1", WaitMs: 0}))},
	} {
		call.Application, call.Instance = "fixture", f.instance
		if quiet {
			call.RequireReadPermit = &quiet
		}
		result, err := f.c.Call(receiptKey(3000+int(panelPageKeys.Add(1)), time.Now()), call)
		if err != nil || result.Answer == nil {
			t.Fatalf("%s: %+v %v", call.Tool, result, err)
		}
		switch a := result.Answer; {
		case a.Contexts != nil:
			out[i] = a.Contexts.Outcome
		case a.Snapshot != nil:
			out[i] = a.Snapshot.Outcome
		case a.Changes != nil:
			out[i] = a.Changes.Outcome
		default:
			t.Fatalf("%s: %+v", call.Tool, result)
		}
	}
	listed, err := f.c.Commands(appmodel.CommandsQuery{Application: "fixture", Instance: f.instance})
	if err != nil || listed.Answer == nil {
		t.Fatalf("Commands: %+v %v", listed, err)
	}
	out[3] = listed.Answer.Outcome
	return out
}

func allPage(outcome appmodel.ReadingOutcome) [4]appmodel.ReadingOutcome {
	return [4]appmodel.ReadingOutcome{outcome, outcome, outcome, outcome}
}

func (f *applicationV3GatewayFixture) asksNothing(t *testing.T) {
	t.Helper()
	rows, _, err := f.g.asks.book.ApplicationHistory()
	if err != nil || len(rows) != 0 {
		t.Fatalf("the page raised %d questions: %+v %v", len(rows), rows, err)
	}
}

func TestPanelOpensAppPageOnFreshAccountAsksNothing(t *testing.T) {
	f, dispatched := panelPageFixture(t)
	for _, quiet := range []bool{true, false} {
		if got := f.page(t, quiet); got != allPage(appmodel.ReadingOutcomePage) {
			t.Fatalf("require_read_permit %v: %v", quiet, got)
		}
	}
	f.asksNothing(t)
	if dispatched.Load() == 0 {
		t.Fatal("no read reached the application")
	}
	if rule := f.g.policy.policy.ReadRule(f.subject, panelReadAction, "app:fixture"); rule.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the page stored a rule: %+v", rule)
	}
}

func TestPanelReaderNeedsApplicationRead(t *testing.T) {
	f, dispatched := panelPageFixture(t)
	if err := f.g.policy.policy.Revoke(f.subject, ActionApplicationRead, "app:fixture"); err != nil {
		t.Fatal(err)
	}
	if got := f.page(t, true); got != allPage(appmodel.ReadingOutcomeNotPermitted) {
		t.Fatalf("without application.read: %v", got)
	}
	f.asksNothing(t)
	if n := dispatched.Load(); n != 0 {
		t.Fatalf("%d reads reached the application", n)
	}
}

// The derived read belongs to the Panel's image alone: another operator
// program and an agent keep the ordinary decision.
func TestPanelReaderRefusesCommandLinePresenterAndAgent(t *testing.T) {
	refuses := func(t *testing.T, f *applicationV3GatewayFixture) {
		t.Helper()
		if f.g.asks == nil {
			t.Fatal("no asks owner")
		}
		quiet := true
		for _, tool := range []string{"app_describe", "app_contexts"} {
			result, err := f.c.Call(receiptKey(3000+int(panelPageKeys.Add(1)), time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: tool, Arguments: `{}`, RequireReadPermit: &quiet})
			if err != nil || result.Answer == nil {
				t.Fatalf("%s: %+v %v", tool, result, err)
			}
			got := appmodel.ReadingOutcomePage
			if result.Answer.Contexts != nil {
				got = result.Answer.Contexts.Outcome
			} else if result.Answer.Description != nil {
				got = result.Answer.Description.Outcome
			}
			if got != appmodel.ReadingOutcomeNotPermitted {
				t.Fatalf("%s read without command.read: %s", tool, got)
			}
		}
	}
	t.Run("another operator program", func(t *testing.T) {
		f, _ := panelPageFixture(t)
		f.g.policy.panels = panelRoster{}
		refuses(t, f)
	})
	t.Run("agent", func(t *testing.T) {
		f, _ := starterFixture(t, false, true)
		if err := f.g.policy.policy.RegisterAction(ActionApplicationRead); err != nil {
			t.Fatal(err)
		}
		if err := f.g.policy.policy.Set(f.subject, ActionApplicationRead, "app:fixture", true); err != nil {
			t.Fatal(err)
		}
		if err := f.g.policy.policy.Revoke(f.subject, panelReadAction, "app:fixture"); err != nil {
			t.Fatal(err)
		}
		refuses(t, f)
	})
}

// A Never allow stored while app_changes waits at the application ends the
// wait at the reply with no batch.
func TestPanelPageChangesEndWhenBlockedWhileWaiting(t *testing.T) {
	f, _ := panelPageFixture(t)
	ref := appmodel.ContextRef{Instance: f.instance, Context: "view", Epoch: "e1"}
	waiting, release := make(chan struct{}), make(chan struct{})
	f.mu.Lock()
	f.answer = func(name string, _ json.RawMessage) []byte {
		if name != "app_changes" {
			return nil
		}
		close(waiting)
		<-release
		raw, _ := appmodel.ToJSON(&appmodel.ChangeBatch{Outcome: appmodel.ReadingOutcomePage, Context: ref, Revision: "r2",
			Changes: []appmodel.Change{{BaseRevision: "r1", Revision: "r2", Patch: `[{"op":"add","path":"/entities/n","value":{}}]`}}})
		return raw
	}
	f.mu.Unlock()
	quiet := true
	type answered struct {
		result applications.CallResult
		err    error
	}
	done := make(chan answered, 1)
	go func() {
		result, err := f.client(openTestWait(t)).Call(receiptKey(3000+int(panelPageKeys.Add(1)), time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "app_changes", RequireReadPermit: &quiet,
			Arguments: string(appmodel.EncodeChangesRequest(&appmodel.ChangesRequest{Context: ref, AfterRevision: "r1", WaitMs: 30000}))})
		done <- answered{result, err}
	}()
	select {
	case <-waiting:
	case got := <-done:
		t.Fatalf("answered before the application waited: %+v %v", got.result, got.err)
	case <-testWait(t):
		t.Fatal("app_changes never reached the application")
	}
	if err := f.g.policy.policy.Set(f.subject, panelReadAction, "app:fixture", false); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case got := <-done:
		if got.err != nil || got.result.Answer == nil || got.result.Answer.Changes == nil ||
			got.result.Answer.Changes.Outcome != appmodel.ReadingOutcomeNotPermitted || len(got.result.Answer.Changes.Changes) != 0 {
			t.Fatalf("after the Never allow: %+v %v", got.result, got.err)
		}
	case <-testWait(t):
		t.Fatal("the waiting app_changes did not answer")
	}
	f.asksNothing(t)
}

// A rights decision that could not be made answers unavailable.
func TestRequireReadPermitUnavailableDecisionAnswersUnavailable(t *testing.T) {
	f, _ := panelPageFixture(t)
	k, err := f.g.load(t.Context(), nil, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	peer, recheck := applicationV3NativePeer(t)
	caller := applicationV3Caller{subject: f.subject, peer: peer, recheck: recheck}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	quiet := true
	got := f.g.classAuthorization(ended, caller, k, applicationV3Invocation{binding: true, class: appmodel.CommandClassRead},
		appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "app_contexts", Arguments: `{}`, RequireReadPermit: &quiet}, "", nil, false)
	if got.outcome != "unavailable" || got.reason != "rights" {
		t.Fatalf("an unread decision answered %s %s", got.outcome, got.reason)
	}
}

// A page read is refused only by a decision that was made: an agent check that
// could not run and an app that changed while its page opened answer
// unavailable, and neither asks.
func TestPanelPageReadThatCouldNotBeDecidedAnswersUnavailable(t *testing.T) {
	t.Run("agent check", func(t *testing.T) {
		f, dispatched := panelPageFixture(t)
		f.g.directory.agentQuestions = nil
		for _, quiet := range []bool{true, false} {
			if got := f.page(t, quiet); got != allPage(appmodel.ReadingOutcomeUnavailable) {
				t.Fatalf("require_read_permit %v: %v", quiet, got)
			}
		}
		if n := dispatched.Load(); n != 0 {
			t.Fatalf("%d reads reached the application", n)
		}
		f.asksNothing(t)
	})
	t.Run("app changed", func(t *testing.T) {
		f, dispatched := panelPageFixture(t)
		f.failAuthority.Store(true)
		if got := f.page(t, true); got != allPage(appmodel.ReadingOutcomeUnavailable) {
			t.Fatalf("the page of a changed app: %v", got)
		}
		if n := dispatched.Load(); n != 0 {
			t.Fatalf("%d reads reached the application", n)
		}
		f.asksNothing(t)
	})
	t.Run("app changed while app_changes waited", func(t *testing.T) {
		f, _ := panelPageFixture(t)
		ref := appmodel.ContextRef{Instance: f.instance, Context: "view", Epoch: "e1"}
		f.mu.Lock()
		f.answer = func(name string, _ json.RawMessage) []byte {
			if name != "app_changes" {
				return nil
			}
			f.failAuthority.Store(true)
			raw, _ := appmodel.ToJSON(&appmodel.ChangeBatch{Outcome: appmodel.ReadingOutcomePage, Context: ref, Revision: "r2",
				Changes: []appmodel.Change{{BaseRevision: "r1", Revision: "r2", Patch: `[{"op":"add","path":"/entities/n","value":{}}]`}}})
			return raw
		}
		f.mu.Unlock()
		quiet := true
		got, err := f.c.Call(receiptKey(3000+int(panelPageKeys.Add(1)), time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: f.instance, Tool: "app_changes", RequireReadPermit: &quiet,
			Arguments: string(appmodel.EncodeChangesRequest(&appmodel.ChangesRequest{Context: ref, AfterRevision: "r1", WaitMs: 0}))})
		if err != nil || got.Answer == nil || got.Answer.Changes == nil || got.Answer.Changes.Outcome != appmodel.ReadingOutcomeUnavailable || len(got.Answer.Changes.Changes) != 0 {
			t.Fatalf("the reply after the change: %+v %v", got, err)
		}
	})
}

// Members each version's rights file knows (decisionFile at 5cb45882b3 and
// 7641e3c4e0). A person's Never allow is the same rule in both: no permit
// and no question id.
var (
	rightsMembers090 = []string{"order", "profile", "actions", "rules", "applied_operator_answers", "descriptions", "selector_rules",
		"bundle_origins", "applied_typed_answers", "default_switches", "publisher_bindings", "audit_head"}
	rightsMembersPreview4 = append([]string{"applied_connects", "migrated_connects", "image_pins"}, rightsMembers090...)
)

func TestPanelPageReadKeeps090NeverAllow(t *testing.T) { panelPageKeepsNeverAllow(t, rightsMembers090) }
func TestPanelPageReadKeepsPreview4NeverAllow(t *testing.T) {
	panelPageKeepsNeverAllow(t, rightsMembersPreview4)
}

func panelPageKeepsNeverAllow(t *testing.T, members []string) {
	for _, never := range []bool{true, false} {
		f, _ := panelPageFixture(t)
		saved := f.g.policy.policy
		file := filepath.Join(t.TempDir(), "rights.json")
		if never {
			if err := saved.Set(f.subject, panelReadAction, "app:fixture", false); err != nil {
				t.Fatal(err)
			}
		}
		raw, err := os.ReadFile(f.g.policy.path)
		if err != nil {
			t.Fatal(err)
		}
		// The file holds only members that version knows, so it is that
		// version's own file.
		var stored map[string]json.RawMessage
		if err := json.Unmarshal(raw, &stored); err != nil {
			t.Fatal(err)
		}
		for member := range stored {
			if !slices.Contains(members, member) {
				t.Fatalf("that version refuses member %q", member)
			}
		}
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		actions, err := saved.Catalogue()
		if err != nil {
			t.Fatal(err)
		}
		policy, err := rights.LoadDecisionPolicy(file, actions)
		closePolicyAtCleanup(t, policy)
		if err != nil {
			t.Fatal(err)
		}
		policy.Definitions = saved.Definitions
		f.g.policy.policy = policy
		// The runtime restores the operators' rules at each start.
		if err := f.g.policy.permitRegisteredApplications(t.Context(), []string{"fixture"}); err != nil {
			t.Fatal(err)
		}
		before := storedRules(t, file)
		want := allPage(appmodel.ReadingOutcomePage)
		if never {
			want = allPage(appmodel.ReadingOutcomeNotPermitted)
		}
		if got := f.page(t, true); got != want {
			t.Fatalf("Never allow %v: %v", never, got)
		}
		f.asksNothing(t)
		rule := policy.ReadRule(f.subject, panelReadAction, "app:fixture")
		if never != (rule.Outcome == rwire.RuleReadOutcomeFound) || never && (rule.Record == nil || rule.Record.Rule.Permit) {
			t.Fatalf("Never allow %v: the stored rule reads %+v", never, rule)
		}
		if after := storedRules(t, file); after != before {
			t.Fatalf("Never allow %v: opening the page changed the rules:\n%s\n%s", never, before, after)
		}
	}
}

func storedRules(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(file)
	var stored struct {
		Rules json.RawMessage `json:"rules"`
	}
	if err = errors.Join(err, json.Unmarshal(raw, &stored)); err != nil || len(stored.Rules) == 0 {
		t.Fatalf("%s: %v", file, err)
	}
	return string(stored.Rules)
}
