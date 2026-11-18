package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The outcomes of completing a recorded operator Allow (asks ASK-R17).
const (
	allowSaved      = "saved"
	allowSuperseded = "superseded"
	allowRefused    = "refused"
	allowWaiting    = "waiting"
	// allowNotRecorded: the id names no answered operator Allow.
	allowNotRecorded = "not_recorded"
)

// allowRevisionAttempts bounds the fresh revisions one completion reads
// while other edits move the state.
const allowRevisionAttempts = 8

// allowFlight is the one completion running for an answer id. Every caller
// for that id joins it; done closes when it ends.
type allowFlight struct {
	done     chan struct{}
	outcome  string
	cause    string
	policy   rwire.PolicyEdit
	selector rwire.SelectorEdit
	err      error
}

// allowFlights runs completions on the runtime's lifetime: the answering
// call's end does not stop them.
type allowFlights struct {
	mu      sync.Mutex
	ctx     context.Context
	stop    context.CancelFunc
	running map[string]*allowFlight
	// logged keeps the last cause logged for each waiting id, so a failure
	// logs once per occurrence and cause.
	logged map[string]string
	// unattachedLogged is set once the start logged that its recorded
	// Allows wait for the app registrations.
	unattachedLogged atomic.Bool
	wg               sync.WaitGroup
	// afterFence, when set by a test, runs between the Book's later-answer
	// check and the save.
	afterFence func()
	// inSave, when set by a test, runs inside the save's rights edit, with
	// the Book record pinned, just before the edit commits.
	inSave func(id string)
}

// startAllowFlights binds completions to ctx; the returned stop cancels the
// running ones and waits for them.
func (a *runtimeAsks) startAllowFlights(ctx context.Context) (stop func()) {
	f := &a.flights
	f.mu.Lock()
	f.ctx, f.stop = context.WithCancel(ctx)
	cancel := f.stop
	f.mu.Unlock()
	return func() {
		cancel()
		f.wg.Wait()
	}
}

// completeAllow starts the completion of answer id, or returns the one
// running. by is the joining operator's subject, the setter when the Book
// kept no operator program with the answer; the zero subject when none
// joined.
func (a *runtimeAsks) completeAllow(id string, by rwire.Subject) *allowFlight {
	f := &a.flights
	f.mu.Lock()
	defer f.mu.Unlock()
	if flight := f.running[id]; flight != nil {
		return flight
	}
	if f.running == nil {
		f.running = map[string]*allowFlight{}
	}
	ctx := f.ctx
	if ctx == nil {
		// Before the runtime follows rights, the completion runs on its own.
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		flight := &allowFlight{done: make(chan struct{}), outcome: allowWaiting, cause: "closing", err: ctx.Err()}
		close(flight.done)
		return flight
	}
	flight := &allowFlight{done: make(chan struct{})}
	f.running[id] = flight
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		a.runAllowFlight(ctx, id, by, flight)
		f.mu.Lock()
		delete(f.running, id)
		f.mu.Unlock()
		close(flight.done)
	}()
	return flight
}

// joinAllow waits for answer id's completion within the caller's lifetime.
// A caller that ends first reads unavailable; the completion goes on.
func (a *runtimeAsks) joinAllow(ctx context.Context, id string, by rwire.Subject) (*allowFlight, error) {
	flight := a.completeAllow(id, by)
	select {
	case <-flight.done:
		return flight, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// recordedOperatorAllow reports whether record is an operator's Allow the
// runtime completes.
func recordedOperatorAllow(record asks.Record) bool {
	return (record.Key == asks.FirstUseKey || record.Key == asks.TypedPermissionKey) && !record.Pending() &&
		record.Option == "allow" && record.AnsweredBy == asks.AnsweredByOperator
}

// The states of a completion's setter.
const (
	setterNamed   = iota // the rule names the returned subject
	setterWaiting        // a configured Panel's image does not open now
	setterNone           // no Panel is configured: no program can set the rule
)

// allowSetter is the subject a completion's rule names: the operator
// program the Book kept with the answer, else the joining operator, else
// the Panel, named only after its image opened and passed the Panel checks.
// The runtime's own subject never sets the person's rule.
func (a *runtimeAsks) allowSetter(ctx context.Context, record asks.Record, joined rwire.Subject) (rwire.Subject, int) {
	owner := a.rights.owner
	switch {
	case record.Operator != "":
		return rwire.Subject{Account: owner, Program: record.Operator}, setterNamed
	case joined.Account == owner && joined.Program != "":
		return joined, setterNamed
	}
	if a.runtimeProgram() == "" {
		return rwire.Subject{}, setterNone
	}
	panel, configured := a.rights.setterPanel(ctx)
	switch {
	case panel != "":
		return rwire.Subject{Account: owner, Program: panel}, setterNamed
	case configured:
		return rwire.Subject{}, setterWaiting
	}
	return rwire.Subject{}, setterNone
}

// allowReceipt reads whether rights holds answer id's completion receipt.
func (a *runtimeAsks) allowReceipt(ctx context.Context, id string) (bool, error) {
	if applied, err := a.rights.policy.AppliedPermissionEffect(id); err != nil || applied {
		return applied, err
	}
	return a.rights.policy.AppliedFirstUseAllowContext(ctx, id)
}

func (a *runtimeAsks) runAllowFlight(ctx context.Context, id string, joined rwire.Subject, flight *allowFlight) {
	waiting := func(cause string, err error) {
		flight.outcome, flight.cause, flight.err = allowWaiting, cause, err
	}
	defer func() { a.noteAllowOutcome(id, flight) }()
	if a == nil || a.book == nil || a.rights == nil || a.rights.policy == nil {
		waiting("unavailable", nil)
		return
	}
	record, found, err := a.book.ApplicationRecord(id)
	if err != nil {
		waiting("book", err)
		return
	}
	if !found || !recordedOperatorAllow(record) {
		flight.outcome = allowNotRecorded
		return
	}
	by, setter := a.allowSetter(ctx, record, joined)
	if setter == setterWaiting {
		waiting("setter", nil)
		return
	}
	if setter == setterNone {
		// No operator is recorded and no Panel is configured: the rule
		// could only name the runtime itself, which never sets a rule for
		// the person. The configuration is fixed for this run, so the save
		// can never be attempted: the Allow is released and the app asks
		// again.
		slog.Warn("asks: a recorded Allow names no program to set its rule; it is released and the app asks again", "question_id", id)
		a.endAllow(id, rwire.Subject{Account: a.rights.owner}, allowRefused, "setter", "", nil, flight)
		return
	}
	authorize := func() error {
		if hook := a.flights.inSave; hook != nil {
			hook(id)
		}
		return ctx.Err()
	}
	typed := record.TypedPermission != nil
	for attempt := 1; attempt <= allowRevisionAttempts; attempt++ {
		saved, err := a.allowReceipt(ctx, id)
		if err != nil {
			waiting("receipt", err)
			return
		}
		if saved {
			// Saved before: rights replays the completed id and writes
			// nothing, applied while its permits stand, conflict once they
			// were revoked or expired.
			revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
			if err == nil {
				if typed {
					flight.selector, _, _, err = a.savePermissionEffectForCaller(ctx, by, revision, id, authorize, false, true, false)
				} else {
					flight.policy, _, _, _, err = a.saveOperatorAllow(ctx, by, revision, id, authorize)
				}
			}
			replay := flight.policy
			selector := flight.selector
			a.allowWasSaved(ctx, id, typed, flight)
			flight.policy, flight.selector, flight.err = replay, selector, err
			return
		}
		revision, _, err := a.rights.policy.SelectorSnapshotContext(ctx)
		if err != nil {
			waiting("rights", err)
			return
		}
		if later, err := a.laterBookAnswer(record, allowTargets(a.rights.owner, record)); err != nil {
			waiting("fence", err)
			return
		} else if later {
			a.endAllow(id, by, allowSuperseded, "later_answer", revision, nil, flight)
			return
		}
		if hook := a.flights.afterFence; hook != nil {
			hook()
		}
		// The save's own store edit compares the answer's position with
		// the targets' present rules and writes only when no later decision
		// governs them.
		check := a.answerCheck(record)
		saving := rights.WithAnswerCheck(ctx, check)
		var outcome rwire.PolicyEditOutcome
		if typed {
			flight.selector, _, _, err = a.savePermissionEffectForCaller(saving, by, revision, id, authorize, false, true, false)
			outcome = flight.selector.Outcome
		} else {
			flight.policy, _, _, _, err = a.saveOperatorAllow(saving, by, revision, id, authorize)
			outcome = flight.policy.Outcome
		}
		switch {
		case check.Later != "" && outcome != rwire.PolicyEditOutcomeApplied:
			a.endAllow(id, by, allowSuperseded, check.Later, revision, nil, flight)
			return
		case outcome == rwire.PolicyEditOutcomeApplied:
			// A report that failed after the commit leaves the save standing.
			a.allowWasSaved(ctx, id, typed, flight)
			flight.err = err
			if err != nil && typed {
				a.reportPermission(fmt.Errorf("permission Allow %s: outcome=%s: %v", id, outcome, err))
			}
			return
		case err == nil && outcome == rwire.PolicyEditOutcomeConflict:
			continue
		case err == nil && outcome == rwire.PolicyEditOutcomeInvalid:
			// Invalid with no attempt is a refusal no later change lifts.
			a.endAllow(id, by, allowRefused, outcome.String(), "", nil, flight)
			return
		case errors.Is(err, rights.ErrAskerImageMissing):
			// Answered by this version with no kept image of the asking
			// program: the image at the path now is never pinned, and the
			// app's next request asks again.
			a.endAllow(id, by, allowSuperseded, "no_asker_image", revision, nil, flight)
			return
		case messageConsentChanged(err):
			// The parties changed since the answer: it decides nothing
			// about the current ones.
			a.endAllow(id, by, allowSuperseded, "parties_changed", revision, nil, flight)
			return
		case err != nil:
			waiting(grants.PermissionErrorClass(err), err)
			if flight.cause == "" {
				flight.cause = "error"
			}
			return
		default:
			waiting(outcome.String(), nil)
			return
		}
	}
	waiting("conflict", nil)
}

// endAllow releases a superseded or refused Allow. A receipt written
// meanwhile keeps it: the completion then ends saved. revision is the rights
// revision the completion read, carried by a superseded answer's conflict.
func (a *runtimeAsks) endAllow(id string, by rwire.Subject, outcome, check, revision string, cause error, flight *allowFlight) {
	record, _, _ := a.book.ApplicationRecord(id)
	slog.Warn("asks: a recorded Allow ends without being saved", "question_id", id, "outcome", outcome, "check", check,
		"asked_audit_seq", record.AskedAuditSeq, "answer_audit_seq", record.AuditSeq, "answer_audit_unread", record.AuditUnread,
		"answer_marked", record.AuditMarked(), "revision", revision)
	released := a.releaseAllow(id, by, check, cause, func() error { return nil }, false, outcome == allowSuperseded)
	if !released {
		if record, found, err := a.book.ApplicationRecord(id); err == nil && found && recordedOperatorAllow(record) {
			flight.outcome, flight.cause = allowWaiting, "release"
			return
		}
	}
	flight.outcome, flight.cause, flight.err = outcome, check, nil
	if outcome == allowRefused {
		flight.policy = rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeInvalid}
		flight.selector = rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeInvalid, Current: []rwire.SelectorRuleRecord{}}
	} else {
		flight.policy = rwire.PolicyEdit{Outcome: rwire.PolicyEditOutcomeConflict, Revision: revision}
		flight.selector = rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeConflict, Revision: revision, Current: []rwire.SelectorRuleRecord{}}
	}
}

// answerCheck is the comparison record's save runs in its store edit
// (rights.WithAnswerCheck): the answer's audit position against every
// target it would permit. The runtime's own edits are no decision.
func (a *runtimeAsks) answerCheck(record asks.Record) *rights.AnswerCheck {
	self := a.runtimeProgram()
	return &rights.AnswerCheck{
		Mark: rights.AnswerMark{Seq: record.AuditSeq, Hash: record.AuditHash, Unread: record.AuditUnread, Marked: record.AuditMarked(),
			AskedSeq: record.AskedAuditSeq, AskedHash: record.AskedAuditHash, Answered: record.Answered},
		Targets: allowTargets(a.rights.owner, record),
		Automatic: func(program string) bool {
			return self != "" && identity.SameSubjectProgram(program, self)
		},
	}
}

// runtimeProgram is the runtime's own program; "" when none is configured.
func (a *runtimeAsks) runtimeProgram() string {
	if len(a.rights.operators) == 0 {
		return ""
	}
	return a.rights.self().Program
}

// allowTargets lists the targets record's Allow would permit. A typed
// effect the save writes as exact rules, a message pair or an application
// permission, also lists those rules: a Remove of one of them is a decision
// on the Allow.
func allowTargets(owner string, record asks.Record) []rights.AnswerTarget {
	if record.TypedPermission != nil {
		effect := record.TypedPermission.Effect
		out := make([]rights.AnswerTarget, 0, 2*len(effect.Selections))
		for _, s := range effect.Selections {
			out = append(out, rights.AnswerTarget{Program: effect.Subject.Program, Action: s.Permission.Action, Typed: true})
		}
		if projected, _, message := grants.AgentMessageLegacyEffect(effect); message {
			for _, s := range projected.Selections {
				var resource string
				if json.Unmarshal(s.Selector.Target, &resource) == nil {
					out = append(out, rights.AnswerTarget{Program: projected.Subject.Program, Action: s.Permission.Action, Resource: resource})
				}
			}
		} else if rules, _, application := grants.ApplicationPermissionRules(effect); application {
			for _, r := range rules {
				out = append(out, rights.AnswerTarget{Program: r.Subject.Program, Action: r.Action, Resource: r.Resource})
			}
		}
		return out
	}
	permission, ok := asks.PermissionForRecord(owner, record)
	if !ok {
		return nil
	}
	out := make([]rights.AnswerTarget, 0, len(permission.Targets))
	for _, t := range permission.Targets {
		out = append(out, rights.AnswerTarget{Program: t.Program, Action: t.Action, Resource: t.Resource})
	}
	return out
}

// laterBookAnswer reports whether the Book records an operator's answer
// other than Allow on one of targets, answered after record's: Don't allow,
// Never or Dismiss. A responder's answer replaces no operator's Allow. The
// order is the Book's answer audit, kept in recording order and trimmed
// oldest first: an answer the audit no longer holds is older than one it
// holds. When it holds neither, the answer time decides, and an equal time
// counts for the other answer.
func (a *runtimeAsks) laterBookAnswer(record asks.Record, targets []rights.AnswerTarget) (bool, error) {
	records, _, err := a.book.ApplicationHistory()
	if err != nil {
		return false, err
	}
	audited, _, _, err := a.book.AuditedAnswers()
	if err != nil {
		return false, err
	}
	// position counts from the newest answer: a lower position is later.
	position := make(map[string]int, len(audited))
	for i, entry := range audited {
		if _, seen := position[entry.ID]; !seen {
			position[entry.ID] = i
		}
	}
	mine, mineAudited := position[record.ID]
	later := func(other asks.Record) bool {
		theirs, theirsAudited := position[other.ID]
		switch {
		case theirsAudited && mineAudited:
			return theirs < mine
		case theirsAudited != mineAudited:
			return theirsAudited
		}
		return !other.Answered.Before(record.Answered)
	}
	for _, other := range records {
		if other.ID == record.ID || other.Pending() || other.Option == "allow" || other.Option == "once" ||
			other.AnsweredBy != asks.AnsweredByOperator || !later(other) {
			continue
		}
		for _, t := range allowTargets(a.rights.owner, other) {
			if slices.ContainsFunc(targets, func(mine rights.AnswerTarget) bool {
				return mine.Typed == t.Typed && mine.Action == t.Action && mine.Resource == t.Resource && identity.SameSubjectProgram(mine.Program, t.Program)
			}) {
				return true, nil
			}
		}
	}
	return false, nil
}

// allowWasSaved ends a completion whose receipt stands.
func (a *runtimeAsks) allowWasSaved(ctx context.Context, id string, typed bool, flight *allowFlight) {
	flight.outcome, flight.cause, flight.err = allowSaved, "", nil
	if !typed {
		a.pairAllowed(ctx, id)
	}
	a.book.NoteEnforced(id)
}

// noteAllowOutcome logs a completion's outcome: a waiting one once per id
// and cause.
func (a *runtimeAsks) noteAllowOutcome(id string, flight *allowFlight) {
	f := &a.flights
	f.mu.Lock()
	if f.logged == nil {
		f.logged = map[string]string{}
	}
	repeat := flight.outcome == allowWaiting && f.logged[id] == flight.cause
	if flight.outcome == allowWaiting {
		f.logged[id] = flight.cause
	} else {
		delete(f.logged, id)
	}
	f.mu.Unlock()
	switch flight.outcome {
	case allowSaved:
		slog.Info("asks: the runtime saved a recorded Allow", "question_id", id)
	case allowRefused:
		slog.Warn("asks: the runtime could not save a recorded Allow: rights refused it", "question_id", id, "class", flight.cause)
	case allowWaiting:
		if !repeat {
			slog.Warn("asks: a recorded Allow waits for the next change", "question_id", id, "cause", flight.cause)
		}
	}
}

// completeRecordedAllows starts the completion of every operator Allow the
// Book records without a receipt. The settle pass runs it at start, after
// each recorded answer, after every rights change and after each wake.
func (a *runtimeAsks) completeRecordedAllows(ctx context.Context) {
	if a == nil || a.book == nil || a.rights == nil || a.rights.policy == nil {
		return
	}
	records, _, err := a.book.ApplicationHistory()
	if err != nil {
		slog.Warn("asks: the recorded Allows could not be read; they complete on the next change", "error", grants.PermissionErrorClass(err))
		return
	}
	var waiting []string
	for _, record := range records {
		if ctx.Err() != nil {
			return
		}
		if !recordedOperatorAllow(record) {
			continue
		}
		if saved, err := a.allowReceipt(ctx, record.ID); err == nil && saved {
			continue
		}
		waiting = append(waiting, record.ID)
	}
	// The waiting set comes from durable state: after a restart the
	// operator observations list every Allow still without its rule.
	if _, err := a.book.AwaitEnforcement(waiting); err != nil {
		slog.Warn("asks: the waiting Allows could not be listed for the operators", "error", grants.PermissionErrorClass(err))
	}
	if ready := a.rights.allowsReady; ready != nil && !ready() {
		// Until the registrations are read, a removal or replacement of an
		// entry may still come; the attach wakes these completions. A
		// registrations folder that does not read keeps them waiting until
		// OpenAbstractions starts again; one unreadable record is set aside
		// and holds back nothing.
		if len(waiting) != 0 && a.flights.unattachedLogged.CompareAndSwap(false, true) {
			slog.Warn("asks: the recorded Allows wait until the app registrations are read", "allows", len(waiting))
		}
		return
	}
	for _, id := range waiting {
		a.completeAllow(id, rwire.Subject{})
	}
}

// followHostView wakes the completions at each publication of the serving
// host view, until ctx ends. It blocks between publications.
func (a *runtimeAsks) followHostView(ctx context.Context) {
	for {
		changed := a.hostViewChanged()
		if changed == nil {
			return
		}
		select {
		case <-changed:
			a.settleSoon()
		case <-ctx.Done():
			return
		}
	}
}

// releaseAllowsOf releases every waiting operator Allow whose targets name
// the removed app: its program, or its registered name in a pair's
// resource. A later registration asks afresh. A Book that does not read,
// or a release that fails, returns an error and releases no more; a saved
// Allow stays as a saved permit.
func (a *runtimeAsks) releaseAllowsOf(name, program string) error {
	if a == nil || a.book == nil || a.rights == nil || a.rights.policy == nil || program == "" && name == "" {
		return nil
	}
	records, _, err := a.book.ApplicationHistory()
	if err != nil {
		return err
	}
	for _, record := range records {
		if !recordedOperatorAllow(record) || !slices.ContainsFunc(allowTargets(a.rights.owner, record), func(t rights.AnswerTarget) bool {
			if program != "" && identity.SameSubjectProgram(t.Program, program) {
				return true
			}
			pair, ok := rights.MetaPairApplication(t.Resource)
			return name != "" && ok && pair == name
		}) {
			continue
		}
		var keepErr error
		released, err := a.book.ReleaseUnsavedAllow(record.ID, func() (bool, error) {
			saved, err := a.allowReceipt(context.Background(), record.ID)
			keepErr = err
			return saved, err
		})
		if err = errors.Join(err, keepErr); err != nil {
			return err
		}
		if released {
			slog.Warn("asks: a recorded Allow was released: its app was removed", "question_id", record.ID, "check", "app_removed",
				"asked_audit_seq", record.AskedAuditSeq, "answer_audit_seq", record.AuditSeq, "answer_audit_unread", record.AuditUnread)
		}
	}
	return nil
}

// releaseResponderAllows releases every Allow a responder recorded before
// before that rights holds no receipt for: the runtime never completes an
// answer the person did not give, and the app asks the person afresh. The
// runtime runs it once as it starts following rights, which covers the
// Allows an earlier version left waiting.
func (a *runtimeAsks) releaseResponderAllows(before time.Time) {
	if a == nil || a.book == nil || a.rights == nil || a.rights.policy == nil {
		return
	}
	released, err := a.book.ReleaseResponderAllows(before, func(id string) (bool, error) {
		if typed, err := a.rights.policy.AppliedPermissionEffect(id); err != nil || typed {
			return true, err
		}
		return a.rights.policy.AppliedFirstUseAllow(id)
	})
	if err != nil {
		slog.Warn("asks: the responders' Allows could not be released; the next start releases them", "error", grants.PermissionErrorClass(err))
		return
	}
	for _, id := range released {
		slog.Info("asks: a responder's Allow was released: the person is asked", "question_id", id)
	}
}
