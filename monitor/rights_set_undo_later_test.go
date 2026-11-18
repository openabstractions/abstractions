package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The person removed the set's rule and later allowed it again in the Panel.
// Undo of the set still takes back the person's own later rule.
func TestSetUndoKeepsALaterReAllow(t *testing.T) {
	subject := rwire.Subject{Account: "a", Program: `C:\apps\chat.exe`}
	rule := rwire.PolicyRule{Subject: subject, Action: "abstraction.model/lookup", Resource: "hf"}
	members := []map[string]any{{
		"changes": []rwire.PolicyChange{{Kind: rwire.ChangeKindRevokeRule, Rule: &rule}},
		"after":   map[string]any{"subject": subject, "action": rule.Action, "resource": "hf", "present": true, "permit": true, "set_at": "2026-12-22T10:00:00Z"},
	}}
	undo, _ := json.Marshal(map[string]any{"members": members})
	record := logwire.Record{Time: "2026-12-22T10:00:00Z", Attrs: map[string]string{"oa_event": rightsChangeActivityEvent, "line": "set1",
		"program": `C:\oa\openabstractions.exe`, "exempt": "false", "change": "give chat permission to find models on Hugging Face", "undo": string(undo)}}
	line, _ := rightsChangeActivityLine(record, newProgramTitler(nil))
	history := &messageHistoryFake{page: logwire.ApplicationLogPage{Outcome: logwire.HistoryPageOutcomePage, AtEnd: true, Records: []logwire.Record{record}}}
	oldHistory := messageActivityHistory
	t.Cleanup(func() { messageActivityHistory = oldHistory })
	messageActivityHistory = func(context.Context) (messageHistoryReader, logwire.ApplicationLogTarget, error) {
		return history, logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: "native-runtime"}, nil
	}
	later := rule
	later.Permit = true
	op := &fakeSetOperator{current: map[string]*rwire.RuleRecord{"hf": {Rule: later,
		SetBy: rwire.Subject{Account: "a", Program: `C:\oa\openabstractions-panel.exe`}, SetAt: "2026-12-22T11:00:00Z"}}}
	saved := rightsChangeUndoOperator
	rightsChangeUndoOperator = func(context.Context) (rightsChangeOperator, error) { return op, nil }
	defer func() { rightsChangeUndoOperator = saved }()
	named, _ := json.Marshal(line.Undo)
	w := httptest.NewRecorder()
	(&servicePanel{}).activityRightsChanges(w, httptest.NewRequest(http.MethodPost, "/activity/rights-changes", strings.NewReader(string(named))))
	if len(op.applied) != 0 {
		t.Fatalf("Undo removed the person's later rule: %d %s %+v", w.Code, w.Body.String(), op.applied)
	}
}
