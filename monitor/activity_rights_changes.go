package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// The Activity lines of rights changes an operator program requested (rights
// RIGHTS-O17, architect ruling A of 2026-11-22): the runtime writes one record
// to its own log for every change it applied, after the person's Allow or for
// an elevated caller without a question (serve runtime_rights_changes.go).
// Each is one row with Undo; the Panel window applies the Undo directly.

const rightsChangeActivityEvent = "rights.change.applied"
const hostRetirementActivityEvent = "rights.host.removed"
const hostBindingMismatchActivityEvent = "host_binding_mismatch"

// rightsChangeUndo is the runtime's recorded Undo: the changes that reverse
// the line, and the exact rule state the change left.
type rightsChangeUndo struct {
	Changes []rwire.PolicyChange `json:"changes"`
	After   *rightsChangeAfter   `json:"after,omitempty"`
	// Members is the Undo of a set of permissions one command wrote: each
	// member is undone while its rule still stands as written.
	Members []rightsChangeUndoMember `json:"members,omitempty"`
}

// rightsChangeAfter is the exact rule a change left.
type rightsChangeAfter struct {
	Subject  rwire.Subject `json:"subject"`
	Action   string        `json:"action"`
	Resource string        `json:"resource"`
	Present  bool          `json:"present"`
	Permit   bool          `json:"permit"`
	// SetAt is when the change wrote the rule; a rule set at another time
	// is the person's later edit and stays.
	SetAt string `json:"set_at,omitempty"`
}

// rightsChangeUndoMember is one member's Undo within a set.
type rightsChangeUndoMember struct {
	Changes []rwire.PolicyChange `json:"changes"`
	After   *rightsChangeAfter   `json:"after"`
}

// maxRightsChangeUndo bounds a recorded Undo.
const maxRightsChangeUndo = 64 << 10

// rightsChangeActivityLine is one rights change line, or false for any other
// record. A record without a readable time or program is left out; an Undo
// the Panel cannot read leaves the line without Undo.
func rightsChangeActivityLine(record logwire.Record, names *programTitler) (activityEvent, bool) {
	program := record.Attrs["program"]
	if record.Attrs["oa_event"] != rightsChangeActivityEvent || program == "" || len(program) > 4096 {
		return activityEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return activityEvent{}, false
	}
	what := "Rights changed by the command line"
	if record.Attrs["exempt"] == "true" {
		what += " running as administrator"
	}
	change := record.Attrs["change"]
	if change == "" {
		change = "changed permissions"
	}
	event := activityEvent{At: at.UnixMilli(), App: names.name(program), Program: program, What: what, Result: upperFirst(messageActivityLabel(change))}
	if _, ok := recordedUndo(record); ok {
		event.Undo = &activityUndo{At: at.UnixMilli(), Line: record.Attrs["line"]}
	}
	return event, true
}

// hostRetirementActivityLine shows the runtime's one recorded retirement per app.
func hostRetirementActivityLine(record logwire.Record, names *programTitler) (activityEvent, bool) {
	program, host := record.Attrs["program"], record.Attrs["host"]
	if record.Attrs["oa_event"] != hostRetirementActivityEvent || !rightsText(program, 4096) || !registryProviderName.MatchString(host) {
		return activityEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return activityEvent{}, false
	}
	app := names.name(program)
	return activityEvent{At: at.UnixMilli(), App: app, Program: program,
		What: app + " can no longer use " + host + ", because " + host + " was removed."}, true
}

// The runtime's saved-permission lines (serve runtime_rights_integrity.go).
// They name no app: OA can't tell which program changed the files.
const (
	rightsIntegrityActivityEvent   = "rights.integrity.mismatch"
	rightsUnavailableActivityEvent = "rights.state.unavailable"
)

func rightsStateActivityLine(record logwire.Record) (activityEvent, bool) {
	var what, result string
	switch record.Attrs["oa_event"] {
	case rightsIntegrityActivityEvent:
		what, result = "Permissions changed unexpectedly", "Check the Permissions page"
	case rightsUnavailableActivityEvent:
		what, result = "Saved permissions are unavailable", "Apps are refused. Put the rights folder back from a backup and restart OpenAbstractions, or start over with a factory reset"
	default:
		return activityEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return activityEvent{}, false
	}
	return activityEvent{At: at.UnixMilli(), App: "OpenAbstractions", What: what, Result: result}, true
}

func hostBindingMismatchActivityLine(record logwire.Record, names *programTitler) (activityEvent, bool) {
	program, host := record.Attrs["program"], record.Attrs["host"]
	if record.Attrs["oa_event"] != hostBindingMismatchActivityEvent ||
		record.Attrs["outcome"] != rwire.DecisionOutcomeNotGranted.String() ||
		!rightsText(program, 4096) || !registryProviderName.MatchString(host) {
		return activityEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, record.Time)
	if err != nil {
		return activityEvent{}, false
	}
	app := names.name(program)
	return activityEvent{At: at.UnixMilli(), App: app, Program: program,
		What: app + " needs permission to use " + host + " again.", Result: "The model server changed"}, true
}

// recordedUndo is a rights change record's stored Undo, when it carries a
// line id and an Undo this Panel reads.
func recordedUndo(record logwire.Record) (rightsChangeUndo, bool) {
	undo, line := record.Attrs["undo"], record.Attrs["line"]
	if record.Attrs["oa_event"] != rightsChangeActivityEvent || undo == "" || line == "" || len(undo) > maxRightsChangeUndo {
		return rightsChangeUndo{}, false
	}
	var decoded rightsChangeUndo
	if json.Unmarshal([]byte(undo), &decoded) != nil || len(decoded.Members) > 64 || len(decoded.Changes) > 32 ||
		len(decoded.Changes) == 0 && len(decoded.Members) == 0 {
		return rightsChangeUndo{}, false
	}
	return decoded, true
}

// findRecordedUndo reads the runtime's own log again for the rights change
// line at at with id line, and returns its stored Undo.
func findRecordedUndo(ctx context.Context, at int64, line string) (rightsChangeUndo, bool, error) {
	reader, target, err := messageActivityHistory(ctx)
	if err != nil {
		return rightsChangeUndo{}, false, err
	}
	cursor := ""
	for range elevatedActivityPages {
		page, err := reader.Read(target, cursor, 64, 65536)
		if err != nil {
			return rightsChangeUndo{}, false, err
		}
		if page.Outcome != logwire.HistoryPageOutcomePage {
			return rightsChangeUndo{}, false, errors.New("the activity history is " + page.Outcome.String())
		}
		for _, record := range page.Records {
			when, err := time.Parse(time.RFC3339Nano, record.Time)
			if err != nil || when.UnixMilli() != at || record.Attrs["line"] != line {
				continue
			}
			undo, ok := recordedUndo(record)
			return undo, ok, nil
		}
		if page.AtEnd || page.Next == "" || page.Next == cursor {
			break
		}
		cursor = page.Next
	}
	return rightsChangeUndo{}, false, nil
}

func upperFirst(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}

// rightsChangeOperator is the rights operator surface Undo uses.
type rightsChangeOperator interface {
	ReadRuleContext(ctx context.Context, subject rightsclient.Subject, action, resource string) (rightsclient.RuleRead, error)
	RequestChangeContext(ctx context.Context, change rwire.PolicyChange, waitMS int64) (rwire.ChangeRequestState, error)
}

// rightsChangeUndoOperator resolves the rights operator per request. Tests
// replace it.
var rightsChangeUndoOperator = func(ctx context.Context) (rightsChangeOperator, error) {
	return panelMachine().ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
}

// activityRightsChanges answers POST {at, line} with the Undo of one rights
// change line. Undo requires the rule the change left to still stand, then
// applies each reversing change as the Panel window: directly, with no
// question.
func (p *servicePanel) activityRightsChanges(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var posted activityUndo
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&posted); err != nil || posted.Line == "" || len(posted.Line) > 64 || posted.At <= 0 {
		http.Error(w, "choose one rights change to undo", http.StatusBadRequest)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	if posted.Connect {
		p.undoConnectActivity(ctx, w, posted)
		return
	}
	// The Undo applied is the one the runtime recorded, read again from its
	// own log; the request names the line only.
	undo, found, err := findRecordedUndo(ctx, posted.At, posted.Line)
	if err != nil {
		panelError(w, err)
		return
	}
	if !found {
		http.Error(w, "This change has no Undo any more.", http.StatusConflict)
		return
	}
	operator, err := rightsChangeUndoOperator(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	members := undo.Members
	if len(members) == 0 {
		members = []rightsChangeUndoMember{{Changes: undo.Changes, After: undo.After}}
	}
	undone, kept := 0, 0
	for _, member := range members {
		if after := member.After; after != nil {
			read, err := operator.ReadRuleContext(ctx, after.Subject, after.Action, after.Resource)
			if err != nil {
				panelError(w, err)
				return
			}
			present := read.Outcome == rightsclient.RuleReadOutcomeFound && read.Record != nil
			if present != after.Present || present && (read.Record.Rule.Permit != after.Permit || after.SetAt != "" && read.Record.SetAt != after.SetAt) {
				kept++
				continue
			}
		}
		for _, change := range member.Changes {
			change, keep := restoreUntilItsEnd(change, member.After != nil, posted.At, time.Now())
			if !keep {
				continue
			}
			change.ExpectedRevision = ""
			state, err := operator.RequestChangeContext(ctx, change, 0)
			if err != nil {
				panelError(w, err)
				return
			}
			if state.Outcome != rwire.ChangeRequestOutcomeApplied {
				panelError(w, errors.New("the rights change could not be undone: "+state.Outcome.String()))
				return
			}
		}
		undone++
	}
	if undone == 0 {
		http.Error(w, "This permission changed since. Nothing was undone.", http.StatusConflict)
		return
	}
	p.logAction(ctx, "rights.change_undo", map[string]string{"rights.changes": strconv.Itoa(undone), "rights.kept": strconv.Itoa(kept)})
	message := "Undone."
	if kept > 0 {
		message = "Undone. " + strconv.Itoa(kept) + " permissions changed since and stay as they are."
		if kept == 1 {
			message = "Undone. 1 permission changed since and stays as it is."
		}
	}
	panelJSON(w, struct {
		Message string `json:"message"`
	}{message})
}

// restoreUntilItsEnd fits a recorded restore of a temporary rule to the time
// left of it: its expiry counted from the line's time at, the moment the
// runtime recorded it. A rule whose time has run out is not restored; for a
// rule change (ruled) the Undo removes the change's rule in its place.
func restoreUntilItsEnd(change rwire.PolicyChange, ruled bool, at int64, now time.Time) (rwire.PolicyChange, bool) {
	if change.Kind != rwire.ChangeKindSetRule || change.TTLMs <= 0 || change.Rule == nil {
		return change, true
	}
	left := change.TTLMs - (now.UnixMilli() - at)
	if left > 0 {
		change.TTLMs = left
		return change, true
	}
	if !ruled {
		return change, false
	}
	rule := *change.Rule
	rule.Permit = false
	return rwire.PolicyChange{Kind: rwire.ChangeKindRevokeRule, Rule: &rule}, true
}
