package main

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"

	"github.com/openabstractions/abstraction-asks/go/catalogue"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A set_rules change is one command's permits for one app: one question,
// and Allow writes every member in one rights edit or none.

// prevalidateSet refuses a set the person must never be asked about: members
// of different apps, a deny, a repeated target, a member the policy refuses,
// a member asked alone, a member the service cannot word, or a question that
// does not fit on one line.
func (c *rightsChanges) prevalidateSet(change rwire.PolicyChange) rwire.ChangeRequestOutcome {
	first := change.Rules[0].Subject
	for i, rule := range change.Rules {
		if !rule.Permit || rule.Subject.Account != c.r.owner || rule.Subject.Account != first.Account ||
			!identity.SameSubjectProgram(rule.Subject.Program, first.Program) || !grants.JoinsSet(rule.Action) {
			return rwire.ChangeRequestOutcomeInvalid
		}
		if rule.Action == credentials.ActionApply {
			value, ok := credentials.ParseResource(rule.Resource)
			if !ok || c.r.savedKeyNamed == nil || !c.r.savedKeyNamed(rule.Subject.Account, value.Name) {
				runtimeDiagnostic(logstore.LevelWarn, "runtime: rights set refused: no saved key is named "+rule.Resource)
				return rwire.ChangeRequestOutcomeInvalid
			}
		}
		for _, earlier := range change.Rules[:i] {
			if earlier.Action == rule.Action && earlier.Resource == rule.Resource {
				return rwire.ChangeRequestOutcomeInvalid
			}
		}
		switch c.r.policy.ReadRule(rule.Subject, rule.Action, rule.Resource).Outcome {
		case rwire.RuleReadOutcomeFound, rwire.RuleReadOutcomeExpired, rwire.RuleReadOutcomeUnknown:
		case rwire.RuleReadOutcomeInvalid:
			return rwire.ChangeRequestOutcomeInvalid
		default:
			return rwire.ChangeRequestOutcomeUnavailable
		}
	}
	words, missing := c.setChangeWords(c.ctx, change)
	if missing != nil {
		runtimeDiagnostic(logstore.LevelWarn, "runtime: rights set refused: no person words for "+missing.Action+" on "+missing.Resource)
		return rwire.ChangeRequestOutcomeInvalid
	}
	if utf8.RuneCountInString(words) > catalogue.MaxSlot {
		runtimeDiagnostic(logstore.LevelWarn, "runtime: rights set refused: its question is longer than one line of "+strconv.Itoa(catalogue.MaxSlot)+" characters")
		return rwire.ChangeRequestOutcomeInvalid
	}
	return rwire.ChangeRequestOutcomePending
}

// leaveOutPermitted drops each member a rule without expiry or a default
// already permits. With none left the set is applied at the current
// revision, with no question; otherwise the state is pending.
func (c *rightsChanges) leaveOutPermitted(ctx context.Context, change rwire.PolicyChange) (rwire.PolicyChange, rwire.ChangeRequestState) {
	kept := make([]rwire.PolicyRule, 0, len(change.Rules))
	reads, _ := c.r.policy.ReadRulesForRestore(ctx, change.Rules)
	revision := ""
	for i, rule := range change.Rules {
		revision = reads[i].Revision
		explained := c.r.policy.ExplainForContext(ctx, rule.Subject, rule.Action, rule.Resource)
		standing := explained.Outcome == rwire.DecisionOutcomePermitted &&
			(explained.Source != nil && *explained.Source == rwire.DecisionSourceAccountDefault ||
				reads[i].Outcome == rwire.RuleReadOutcomeFound && reads[i].Record != nil && reads[i].Record.Rule.Permit && reads[i].Record.Expires == "")
		if !standing {
			kept = append(kept, rule)
		}
	}
	if len(kept) == 0 {
		return change, rwire.ChangeRequestState{Outcome: rwire.ChangeRequestOutcomeApplied, Revision: revision}
	}
	if len(kept) < len(change.Rules) {
		change.Rules = kept
		if words, _ := c.setChangeWords(ctx, change); utf8.RuneCountInString(words) > catalogue.MaxSlot {
			return change, rwire.ChangeRequestState{Outcome: rwire.ChangeRequestOutcomeInvalid}
		}
	}
	return change, rwire.ChangeRequestState{Outcome: rwire.ChangeRequestOutcomePending}
}

// applySet writes every member in one edit. Its undo holds one change per
// member, in member order; a member whose earlier rule is tied to its host
// has an empty change and reports hostUndoUnavailable.
func (c *rightsChanges) applySet(ctx context.Context, by rwire.Subject, change rwire.PolicyChange, authorize func() error) (rwire.PolicyEdit, []rwire.PolicyChange, []string, bool, error) {
	reads, restorable := c.r.policy.ReadRulesForRestore(ctx, change.Rules)
	expected := change.ExpectedRevision
	if expected == "" {
		expected = reads[0].Revision
	}
	permit := true
	edit := rights.RuleEdit{By: by, Permit: &permit}
	if change.TTLMs > 0 || change.Why != "" {
		edit.Exact, edit.TTL, edit.Why = true, time.Duration(change.TTLMs)*time.Millisecond, change.Why
	}
	policyEdit, written, err := c.r.policy.ChangeRuleSet(ctx, expected, change.Rules, edit, authorize)
	var undo []rwire.PolicyChange
	hostUndoUnavailable := false
	consistent := true
	for _, read := range reads {
		consistent = consistent && read.Revision == expected
	}
	if consistent {
		now := c.now()
		for i, rule := range change.Rules {
			if reads[i].Outcome == rwire.RuleReadOutcomeFound && !restorable[i] {
				hostUndoUnavailable = true
				undo = append(undo, rwire.PolicyChange{})
				continue
			}
			member := rule
			undo = append(undo, ruleUndo(rwire.PolicyChange{Kind: rwire.ChangeKindSetRule, Rule: &member}, reads[i], now)...)
		}
	}
	return policyEdit, undo, written, hostUndoUnavailable, err
}

// setUndoMembers pairs each member's undo with the rule the set left and the
// time its edit wrote it.
func setUndoMembers(change rwire.PolicyChange, undo []rwire.PolicyChange, written []string) []changeUndoMember {
	var members []changeUndoMember
	for i, rule := range change.Rules {
		if i >= len(undo) || undo[i].Kind == 0 || i >= len(written) || written[i] == "" {
			continue
		}
		members = append(members, changeUndoMember{Changes: []rwire.PolicyChange{undo[i]},
			After: &changeAfter{Subject: rule.Subject, Action: rule.Action, Resource: rule.Resource, Present: true, Permit: true, SetAt: written[i]}})
	}
	return members
}

// changeText is a change's wording; a set names its app by the app's
// registered title.
func (c *rightsChanges) changeText(ctx context.Context, change rwire.PolicyChange) string {
	if change.Kind == changeKindSet {
		words, _ := c.setChangeWords(ctx, change)
		return words
	}
	return changeWords(change, c.r.sourceTitleOn(ctx))
}

func (c *rightsChanges) setChangeWords(ctx context.Context, change rwire.PolicyChange) (string, *rwire.PolicyRule) {
	title := ""
	if c.r.applications != nil {
		var err error
		if title, err = c.r.applications.applicationDisplayTitleForProgram(ctx, change.Rules[0].Subject.Program); err != nil {
			slog.Warn("runtime: an app's registered title could not be read; it reads by its file name", "program", change.Rules[0].Subject.Program, "error", err)
		}
	}
	return setChangeWords(change, title, c.r.sourceTitleOn(ctx))
}

// setChangeWords is a set's wording, completing "Let <requester> ...?":
// "give Chat Check permission to use AI models from OpenRouter and use your
// saved key “openrouter”". app is the app's registered title; without one
// the app reads by its file name. It reports the first member it cannot word.
func setChangeWords(change rwire.PolicyChange, app string, source func(string) string) (string, *rwire.PolicyRule) {
	words, missing := grants.SetWordsTitled(change.Rules, source)
	if missing != nil {
		return "", missing
	}
	if app == "" {
		app = programFileStem(identity.NormalizeSubjectProgram(change.Rules[0].Subject.Program))
	}
	if app == "" {
		app = "an app"
	}
	return "give " + app + " permission to " + words, nil
}

func appendNew(items []string, item string) []string {
	for _, have := range items {
		if have == item {
			return items
		}
	}
	return append(items, item)
}

// listSlot joins items with ", " within one question slot. A list that does
// not fit ends with "and N more" and writes a log line; the full list is in
// rights requests and the Activity line.
func listSlot(name string, items []string) string {
	text := strings.Join(items, ", ")
	if utf8.RuneCountInString(text) <= catalogue.MaxSlot {
		return slotWords(text)
	}
	for n := len(items) - 1; n > 0; n-- {
		cut := strings.Join(items[:n], ", ") + " and " + strconv.Itoa(len(items)-n) + " more"
		if utf8.RuneCountInString(cut) <= catalogue.MaxSlot {
			runtimeDiagnostic(logstore.LevelInfo, "runtime: rights set question lists "+strconv.Itoa(n)+" of "+strconv.Itoa(len(items))+" "+name+" values")
			return slotWords(cut)
		}
	}
	return slotWords(strconv.Itoa(len(items)) + " " + name + " values")
}
