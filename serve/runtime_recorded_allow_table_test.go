package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// allowOrderCase is one row of the order table: when the person's Undo
// (Allow then Remove) or Block on the asked target happens, whether the
// rights audit read when the question was raised and when it was answered,
// a restart between question and answer, and what happened to the audit
// before the completion.
type allowOrderCase struct {
	name string
	// when is "before" the question, "between" question and answer,
	// "after" the answer, or "" for no decision.
	when, decision string
	// asked and answered are the audit reader at the question and at the
	// answer: "read", "held" (the read fails) or "none" (no reader, as the
	// previous version recorded).
	asked, answered string
	restart         bool
	// audit is "", "rotated" (the kept audit starts after the question),
	// "broken" (an entry does not parse) or "replaced" (a replaced-state
	// marker and an edit on another target follow the answer).
	audit string
	// noImage raises the question with no kept image of the asking
	// program, as an unsigned program whose file did not read leaves it.
	noImage bool
	want    string
	cause   string
}

var allowOrderCases = []allowOrderCase{
	{name: "undo before, all read", when: "before", decision: "undo", asked: "read", answered: "read", want: allowSaved},
	{name: "undo before, answer held", when: "before", decision: "undo", asked: "read", answered: "held", want: allowSaved},
	{name: "undo before, question and answer held", when: "before", decision: "undo", asked: "held", answered: "held", want: allowSaved},
	{name: "undo before, previous version record", when: "before", decision: "undo", asked: "none", answered: "none", want: allowSaved},
	{name: "undo between, previous version record", when: "between", decision: "undo", asked: "none", answered: "none", want: allowSaved},
	{name: "undo after, previous version record", when: "after", decision: "undo", asked: "none", answered: "none", want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "undo after, question and answer held", when: "after", decision: "undo", asked: "held", answered: "held", want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "block before, previous version record", when: "before", decision: "block", asked: "none", answered: "none", want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "undo before, restart, answer held", when: "before", decision: "undo", asked: "read", answered: "held", restart: true, want: allowSaved},
	{name: "block before, answer held", when: "before", decision: "block", asked: "read", answered: "held", want: allowSaved},
	{name: "undo between, all read", when: "between", decision: "undo", asked: "read", answered: "read", want: allowSaved},
	{name: "undo between, answer held", when: "between", decision: "undo", asked: "read", answered: "held", want: allowSaved},
	{name: "undo between, restart, answer held", when: "between", decision: "undo", asked: "read", answered: "held", restart: true, want: allowSaved},
	{name: "block between, all read", when: "between", decision: "block", asked: "read", answered: "read", want: allowSaved},
	{name: "block between, answer held", when: "between", decision: "block", asked: "read", answered: "held", want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "undo after, all read", when: "after", decision: "undo", asked: "read", answered: "read", want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "undo after, answer held", when: "after", decision: "undo", asked: "read", answered: "held", want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "undo after, restart, answer held", when: "after", decision: "undo", asked: "read", answered: "held", restart: true, want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "block after, all read", when: "after", decision: "block", asked: "read", answered: "read", want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "block after, answer held", when: "after", decision: "block", asked: "read", answered: "held", want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "block after, previous version record", when: "after", decision: "block", asked: "none", answered: "none", want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "no decision, question and answer held", asked: "held", answered: "held", want: allowSaved},
	{name: "undo between, answer held, rotated", when: "between", decision: "undo", asked: "read", answered: "held", audit: "rotated", want: allowSaved},
	{name: "block between, answer held, rotated", when: "between", decision: "block", asked: "read", answered: "held", audit: "rotated", want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "no asking image, all read", asked: "read", answered: "read", noImage: true, want: allowSuperseded, cause: "no_asker_image"},
	{name: "no asking image, answer held", asked: "read", answered: "held", noImage: true, want: allowSuperseded, cause: "no_asker_image"},
	{name: "undo between, answer held, broken", when: "between", decision: "undo", asked: "read", answered: "held", audit: "broken", want: allowWaiting},
	{name: "undo after, all read, broken", when: "after", decision: "undo", asked: "read", answered: "read", audit: "broken", want: allowWaiting},
	{name: "block after, all read, broken", when: "after", decision: "block", asked: "read", answered: "read", audit: "broken", want: allowSuperseded, cause: rights.LaterDecisionEdit},
	{name: "undo after, all read, rotated", when: "after", decision: "undo", asked: "read", answered: "read", audit: "rotated", want: allowSaved},
	{name: "replaced after, question and answer held", asked: "held", answered: "held", audit: "replaced", want: allowSaved},
	{name: "block after, all read, rotated", when: "after", decision: "block", asked: "read", answered: "read", audit: "rotated", want: allowSuperseded, cause: rights.LaterDecisionEdit},
}

// TestRecordedAllowOrder runs each row of the order table through the real
// Book, the rights store and the runtime's completion.
func TestRecordedAllowOrder(t *testing.T) {
	for _, tc := range allowOrderCases {
		t.Run(tc.name, func(t *testing.T) {
			f, id := allowOrderFixture(t, tc)
			flight := waitAllowFlight(t, f.a, id)
			if flight.outcome != tc.want || tc.cause != "" && flight.cause != tc.cause {
				t.Fatalf("completion %+v, want %s %s", flight, tc.want, tc.cause)
			}
			saved, err := f.a.rights.policy.AppliedFirstUseAllow(id)
			if err != nil || saved != (tc.want == allowSaved) {
				t.Fatalf("receipt %v %v", saved, err)
			}
			if tc.want == allowWaiting {
				// A broken audit takes no save: the Allow stays recorded.
				if _, found, err := f.a.book.ApplicationRecord(id); err != nil || !found {
					t.Fatalf("the waiting Allow is gone: %t %v", found, err)
				}
				return
			}
			if tc.want == allowSaved {
				if d := f.a.rights.policy.Decide(f.target, "abstraction.model/lookup", "hf"); d.Outcome != rwire.DecisionOutcomePermitted {
					t.Fatalf("decision %+v", d)
				}
				return
			}
			if flight.policy.Revision == "" || flight.selector.Revision == "" {
				t.Fatalf("a superseded answer carries no revision: %+v %+v", flight.policy, flight.selector)
			}
			if _, found, err := f.a.book.ApplicationRecord(id); err != nil || found {
				t.Fatalf("the replaced Allow stayed: %t %v", found, err)
			}
		})
	}
}

// An audit that does not read at the completion keeps the Allow waiting;
// the completion after it reads again saves it.
func TestRecordedAllowWaitsWhileTheAuditIsHeld(t *testing.T) {
	f, id := allowOrderFixture(t, allowOrderCase{when: "between", decision: "undo", asked: "read", answered: "held"})
	f.a.rights.policy.Close()
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowWaiting {
		t.Fatalf("completion while held %+v", flight)
	}
	f.reload(t, []string{"abstraction.model/lookup"})
	allowOrderOperators(f)
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
		t.Fatalf("completion after the audit reads %+v", flight)
	}
}

func allowOrderOperators(f *operatorAllowFixture) {
	f.a.rights.operators = []string{filepath.Join(filepath.Dir(f.panel.Program), "openabstractions.exe")}
}

func allowOrderReader(f *operatorAllowFixture, mode string) {
	switch mode {
	case "read":
		a := f.a
		f.a.book.SetAuditSeq(func() (uint64, string, error) { return a.rights.policy.AuditMark(context.Background()) })
	case "held":
		f.a.book.SetAuditSeq(func() (uint64, string, error) { return 0, "", errors.New("test: the audit is held") })
	default:
		f.a.book.SetAuditSeq(nil)
	}
}

// allowOrderDecide makes the decision in a millisecond of its own: the
// audit stamps it apart from the answer.
func allowOrderDecide(t *testing.T, f *operatorAllowFixture, decision string) {
	t.Helper()
	nextMillisecond()
	defer nextMillisecond()
	yes, no := true, false
	if decision == "block" {
		setRule(t, f, &no, f.panel)
		return
	}
	setRule(t, f, &yes, f.panel)
	setRule(t, f, nil, f.panel)
}

// nextMillisecond returns once the clock has passed the current
// millisecond, the audit stamp's resolution.
func nextMillisecond() {
	start := time.Now().Truncate(time.Millisecond)
	for !time.Now().Truncate(time.Millisecond).After(start) {
		runtime.Gosched()
	}
}

func allowOrderFixture(t *testing.T, tc allowOrderCase) (*operatorAllowFixture, string) {
	t.Helper()
	const action, resource = "abstraction.model/lookup", "hf"
	f := newOperatorAllowFixture(t, []string{action})
	allowOrderOperators(f)
	if tc.when == "before" {
		allowOrderDecide(t, f, tc.decision)
	}
	allowOrderReader(f, tc.asked)
	if !tc.noImage {
		image := writeImage(t, f.target.Account, f.target.Program, []byte("the requester that asked"), time.Now())
		f.a.admit(t.Context(), f.target, func() asks.Publisher { return asks.Publisher{Image: image} }, action, resource)
	}
	q := f.question(t, action, resource)
	if tc.noImage {
		writeImage(t, f.target.Account, f.target.Program, []byte("an unsigned requester"), time.Now())
	}
	if tc.restart {
		f.a.rights.policy.Close()
		f.reload(t, []string{action})
		allowOrderOperators(f)
	}
	if tc.when == "between" {
		allowOrderDecide(t, f, tc.decision)
	}
	allowOrderReader(f, tc.answered)
	if _, outcome, err := f.a.book.AnswerLegacyApplicationAs(q.ID, "allow", true, f.panel.Program, nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	if tc.when == "after" {
		allowOrderDecide(t, f, tc.decision)
	}
	audit := rights.AuditPathFor(f.path)
	switch tc.audit {
	case "rotated":
		data, err := os.ReadFile(audit)
		if err != nil {
			t.Fatal(err)
		}
		lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
		if err := os.WriteFile(audit, append(lines[len(lines)-1], '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	case "replaced":
		nextMillisecond()
		other := []byte(`{"program":"C:\\other\\tool.exe","action":"abstraction.model/lookup","resource":"hf"}`)
		replaced := &rights.FileAuditLog{Path: audit}
		for _, state := range []string{strings.Repeat("ab", 32), strings.Repeat("cd", 32)} {
			if _, err := replaced.Append(t.Context(), nil, state, []rights.AuditChange{{Kind: "rule", Change: "added", After: other}}); err != nil {
				t.Fatal(err)
			}
		}
	case "broken":
		file, err := os.OpenFile(audit, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = file.WriteString("{not an entry\n")
		if err = errors.Join(err, file.Close()); err != nil {
			t.Fatal(err)
		}
	}
	return f, q.ID
}
