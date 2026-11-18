package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

type fakeChangeOperator struct {
	current *rwire.RuleRecord
	applied []rwire.PolicyChange
}

func (f *fakeChangeOperator) ReadRuleContext(_ context.Context, subject rightsclient.Subject, action, resource string) (rightsclient.RuleRead, error) {
	if f.current == nil {
		return rightsclient.RuleRead{Outcome: rightsclient.RuleReadOutcomeUnknown, Revision: "r"}, nil
	}
	return rightsclient.RuleRead{Outcome: rightsclient.RuleReadOutcomeFound, Revision: "r", Record: f.current}, nil
}

func (f *fakeChangeOperator) RequestChangeContext(_ context.Context, change rwire.PolicyChange, _ int64) (rwire.ChangeRequestState, error) {
	f.applied = append(f.applied, change)
	return rwire.ChangeRequestState{Outcome: rwire.ChangeRequestOutcomeApplied, ID: "x", Change: &change}, nil
}

// A rights change line reads who changed what. Its Undo names the line only:
// the Panel reads the runtime's own log again and applies the Undo recorded
// there, and only while the rule the change left stands (rights RIGHTS-O17,
// security review 2026-11-22).
func TestRightsChangeActivityLineAndUndo(t *testing.T) {
	subject := rwire.Subject{Account: "a", Program: `C:\apps\opencode.exe`}
	rule := rwire.PolicyRule{Subject: subject, Action: "abstraction.job/acceptance.submit", Resource: "job:download"}
	undo, _ := json.Marshal(map[string]any{
		"changes": []rwire.PolicyChange{{Kind: rwire.ChangeKindRevokeRule, Rule: &rule}},
		"after":   map[string]any{"subject": subject, "action": rule.Action, "resource": rule.Resource, "present": true, "permit": true},
	})
	record := logwire.Record{Time: "2026-11-22T10:00:00Z", Attrs: map[string]string{"oa_event": rightsChangeActivityEvent, "line": "line1",
		"program": `C:\oa\openabstractions.exe`, "exempt": "true", "change": "give opencode permission to download files", "undo": string(undo)}}
	line, ok := rightsChangeActivityLine(record, newProgramTitler(nil))
	if !ok || line.What != "Rights changed by the command line running as administrator" || line.Result != "Give opencode permission to download files" || line.Undo == nil || line.Undo.Line != "line1" {
		t.Fatalf("line %+v %v", line, ok)
	}
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{record}}}
	oldHistory := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = oldHistory })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}

	post := func(op *fakeChangeOperator, body string) int {
		saved := rightsChangeUndoOperator
		rightsChangeUndoOperator = func(context.Context) (rightsChangeOperator, error) { return op, nil }
		defer func() { rightsChangeUndoOperator = saved }()
		w := httptest.NewRecorder()
		(&servicePanel{}).activityRightsChanges(w, httptest.NewRequest(http.MethodPost, "/activity/rights-changes", strings.NewReader(body)))
		return w.Code
	}
	named, _ := json.Marshal(line.Undo)
	standing := func() *fakeChangeOperator {
		return &fakeChangeOperator{current: &rwire.RuleRecord{Rule: rwire.PolicyRule{Subject: subject, Action: rule.Action, Resource: rule.Resource, Permit: true}}}
	}
	// A posted change list is no Undo: only the recorded one applies.
	forged := standing()
	if code := post(forged, `{"at":1,"line":"other","changes":[{"Kind":"set_rule"}]}`); code != http.StatusConflict || len(forged.applied) != 0 {
		t.Fatalf("an unrecorded Undo: %d %+v", code, forged.applied)
	}
	changed := &fakeChangeOperator{current: &rwire.RuleRecord{Rule: rwire.PolicyRule{Subject: subject, Action: rule.Action, Resource: rule.Resource, Permit: false}}}
	if code := post(changed, string(named)); code != http.StatusConflict || len(changed.applied) != 0 {
		t.Fatalf("Undo of a rule changed since: %d %+v", code, changed.applied)
	}
	ok2 := standing()
	if code := post(ok2, string(named)); code != http.StatusOK || len(ok2.applied) != 1 || ok2.applied[0].Kind != rwire.ChangeKindRevokeRule {
		t.Fatalf("Undo: %d %+v", code, ok2.applied)
	}
}

type fakeSetOperator struct {
	fakeChangeOperator
	current map[string]*rwire.RuleRecord
}

func (f *fakeSetOperator) ReadRuleContext(_ context.Context, _ rightsclient.Subject, _, resource string) (rightsclient.RuleRead, error) {
	if record := f.current[resource]; record != nil {
		return rightsclient.RuleRead{Outcome: rightsclient.RuleReadOutcomeFound, Revision: "r", Record: record}, nil
	}
	return rightsclient.RuleRead{Outcome: rightsclient.RuleReadOutcomeUnknown, Revision: "r"}, nil
}

// The Undo of a set takes back each member that still stands as the request
// wrote it and keeps the members the person changed since.
func TestBundleUndoKeepsLaterEdits(t *testing.T) {
	subject := rwire.Subject{Account: "a", Program: `C:\apps\chat.exe`}
	var members []map[string]any
	for _, resource := range []string{"hf", "ollama"} {
		rule := rwire.PolicyRule{Subject: subject, Action: "abstraction.model/lookup", Resource: resource}
		members = append(members, map[string]any{
			"changes": []rwire.PolicyChange{{Kind: rwire.ChangeKindRevokeRule, Rule: &rule}},
			"after":   map[string]any{"subject": subject, "action": rule.Action, "resource": resource, "present": true, "permit": true},
		})
	}
	undo, _ := json.Marshal(map[string]any{"changes": []rwire.PolicyChange{}, "members": members})
	record := logwire.Record{Time: "2026-12-22T10:00:00Z", Attrs: map[string]string{"oa_event": rightsChangeActivityEvent, "line": "set1",
		"program": `C:\oa\openabstractions.exe`, "exempt": "false", "change": "give chat permission to look up models in the registries “hf” and “ollama”", "undo": string(undo)}}
	line, ok := rightsChangeActivityLine(record, newProgramTitler(nil))
	if !ok || line.Undo == nil {
		t.Fatalf("a set's line has no Undo: %+v", line)
	}
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{record}}}
	oldHistory := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = oldHistory })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	// The person turned off the ollama row since; hf stands as written.
	op := &fakeSetOperator{current: map[string]*rwire.RuleRecord{
		"hf": {Rule: rwire.PolicyRule{Subject: subject, Action: "abstraction.model/lookup", Resource: "hf", Permit: true}},
	}}
	saved := rightsChangeUndoOperator
	rightsChangeUndoOperator = func(context.Context) (rightsChangeOperator, error) { return op, nil }
	defer func() { rightsChangeUndoOperator = saved }()
	named, _ := json.Marshal(line.Undo)
	w := httptest.NewRecorder()
	(&servicePanel{}).activityRightsChanges(w, httptest.NewRequest(http.MethodPost, "/activity/rights-changes", strings.NewReader(string(named))))
	if w.Code != http.StatusOK || len(op.applied) != 1 || op.applied[0].Rule.Resource != "hf" || !strings.Contains(w.Body.String(), "1 permission changed since") {
		t.Fatalf("set Undo: %d %s %+v", w.Code, w.Body.String(), op.applied)
	}
}

// A temporary rule a late Undo restores ends when it would have ended; one
// whose time has run out is removed rather than restored.
func TestLateUndoRestoresATemporaryRuleUntilItsEnd(t *testing.T) {
	rule := rwire.PolicyRule{Subject: rwire.Subject{Account: "a", Program: `C:\apps\chat.exe`}, Action: "abstraction.model/lookup", Resource: "hf", Permit: true}
	restore := rwire.PolicyChange{Kind: rwire.ChangeKindSetRule, Rule: &rule, TTLMs: 60_000}
	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	got, keep := restoreUntilItsEnd(restore, true, at.UnixMilli(), at.Add(20*time.Second))
	if !keep || got.Kind != rwire.ChangeKindSetRule || got.TTLMs != 40_000 {
		t.Fatalf("restore 20s later: %+v %v", got, keep)
	}
	got, keep = restoreUntilItsEnd(restore, true, at.UnixMilli(), at.Add(2*time.Minute))
	if !keep || got.Kind != rwire.ChangeKindRevokeRule {
		t.Fatalf("restore after its end: %+v %v", got, keep)
	}
	if _, keep = restoreUntilItsEnd(restore, false, at.UnixMilli(), at.Add(2*time.Minute)); keep {
		t.Fatal("an ended restore without its rule state was applied")
	}
}
