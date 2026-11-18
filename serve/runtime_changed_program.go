package main

import (
	"context"

	"encoding/hex"
	"log/slog"
	"strings"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func changedProgramDigest(v string) bool {
	raw, err := hex.DecodeString(v)
	return err == nil && len(raw) == 32 && strings.ToLower(v) == v
}

func changedProgramTarget(record asks.Record) (asks.ProgramReviewTarget, bool) {
	if record.Key != asks.ProgramReviewKey || record.AskerProgram != "" || record.Content == nil {
		return asks.ProgramReviewTarget{}, false
	}
	facts, err := asks.ProgramReviewFactsFromSlots(record.Content.Slots)
	if err != nil || len(facts.Targets) != 1 || facts.Targets[0].Cause != asks.ProgramReviewUnsignedChanged {
		return asks.ProgramReviewTarget{}, false
	}
	return facts.Targets[0], true
}

// askChangedProgram admits the person's one review of a changed unsigned app
// image that rights refused to continue. A new change withdraws the earlier
// pending question for the same program.
func (a *runtimeAsks) askChangedProgram(ctx context.Context, subject rwire.Subject, approved string, now rights.AppImage) bool {
	life := context.WithoutCancel(ctx)
	if a == nil || a.book == nil || a.rights == nil || a.rights.policy == nil || subject.Account != a.rights.owner ||
		!changedProgramDigest(approved) || !changedProgramDigest(now.Digest) {
		return false
	}
	title := ""
	if a.rights.applications != nil {
		title = a.rights.applications.applicationTitleForProgram(subject.Program)
	}
	if title == "" {
		title = programFileStem(subject.Program)
	}
	if title == "" {
		return false
	}
	a.changedMu.Lock()
	defer a.changedMu.Unlock()
	if a.changedReviews == nil {
		a.changedReviews = make(map[string]*changedReview)
	}
	for id, review := range a.changedReviews {
		if !samePrograms(review.target.Program, subject.Program) {
			continue
		}
		if review.applying {
			return true
		}
		if review.target.Revision == approved && review.target.Image == now.Digest {
			current, found, err := a.book.ApplicationRecord(id)
			if err != nil {
				a.report(err)
				return false
			}
			if found && (current.Pending() || current.AnsweredBy == asks.AnsweredByOperator) {
				return true
			}
		}
		delete(a.changedReviews, id)
	}
	for _, record := range a.book.List(true) {
		target, ok := changedProgramTarget(record)
		if !ok || !samePrograms(target.Program, subject.Program) {
			continue
		}
		if target.Revision == approved && strings.EqualFold(target.Image, now.Digest) {
			a.trackChangedProgramLocked(life, record, target)
			return true
		}
		if _, err := a.book.WithdrawProgramReview(record.ID); err != nil {
			a.report(err)
			return false
		}
	}
	generation, err := applicationToken()
	if err != nil {
		a.report(err)
		return false
	}
	target := asks.ProgramReviewTarget{Program: subject.Program, Revision: approved, Image: now.Digest,
		FileKey: generation, Spec: approved, Cause: asks.ProgramReviewUnsignedChanged,
		Supported: true, Title: title}
	slots, err := asks.ProgramReviewSlots(asks.ProgramReviewFacts{Targets: []asks.ProgramReviewTarget{target}})
	if err != nil {
		a.report(err)
		return false
	}
	requestKey := "changed-program-" + generation
	record, outcome, err := a.book.AskApplicationFrom(a.scope, a.display, requestKey, asks.ProgramReviewKey, slots,
		listen.Seen{Why: "the person's review of a changed unsigned program image"}, asks.Publisher{})
	if err != nil {
		a.report(err)
		return false
	}
	if outcome != "pending" || !record.Pending() {
		return false
	}
	a.trackChangedProgramLocked(life, record, target)
	return true
}

type changedReview struct {
	target   asks.ProgramReviewTarget
	applying bool
}

// changedMu serializes admission and the claim of an answer. Directory and
// policy edits run after releasing it.
func (a *runtimeAsks) trackChangedProgramLocked(ctx context.Context, record asks.Record, target asks.ProgramReviewTarget) {
	a.changedReviews[record.ID] = &changedReview{target: target}
	a.followChangedProgram(ctx, record)
}

func (a *runtimeAsks) forgetChangedProgram(id string) {
	a.changedMu.Lock()
	defer a.changedMu.Unlock()
	delete(a.changedReviews, id)
}

func (a *runtimeAsks) claimChangedProgram(id string, target asks.ProgramReviewTarget) bool {
	a.changedMu.Lock()
	defer a.changedMu.Unlock()
	active := a.changedReviews[id]
	if active == nil || active.applying || active.target != target {
		return false
	}
	active.applying = true
	return true
}

func (a *runtimeAsks) followChangedProgram(ctx context.Context, record asks.Record) {
	go func() {
		defer a.forgetChangedProgram(record.ID)
		wait := time.Until(a.book.PendingUntil(record))
		if wait < 0 {
			wait = 0
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-a.book.Decided(record.ID):
		case <-timer.C:
		}
		current, found, err := a.book.ApplicationRecord(record.ID)
		if err != nil || !found || current.Pending() {
			return
		}
		a.applyChangedProgramAnswer(ctx, current)
	}()
}

func (a *runtimeAsks) applyChangedProgramAnswer(ctx context.Context, record asks.Record) {
	if record.Pending() || record.AnsweredBy != asks.AnsweredByOperator {
		return
	}
	target, ok := changedProgramTarget(record)
	if !ok {
		return
	}
	allow := false
	switch record.Option {
	case "keep":
		allow = true
	case "not_now":
	default:
		return
	}
	if !a.claimChangedProgram(record.ID, target) {
		return
	}
	subject := rwire.Subject{Account: a.rights.owner, Program: target.Program}
	d := a.rights.applications
	if !allow && d != nil {
		defer d.settleAgentAdmissionChange(ctx)()
		if !d.lock(ctx) {
			return
		}
		defer d.unlock()
		d.agentAdmissionChanged()
	}
	changed, err := a.rights.policy.ResolveChangedProgram(ctx, subject, target.Revision, target.Image, allow)
	if err != nil {
		slog.Warn("asks: changed program answer was not applied", "program", target.Program, "error", err)
		return
	}
	if !changed {
		return
	}
	if !allow && a.rights.applications != nil {
		if err := d.finishRefusalsLocked(ctx, a.rights.policy); err != nil {
			slog.Warn("asks: changed program enrollment was not ended", "program", target.Program, "error", err)
		}
	}
}

// changedProgramQuestion returns a pending changed-program question about
// program, taking the place of that program's first-use question.
func (a *runtimeAsks) changedProgramQuestion(program string) string {
	if a == nil || a.book == nil {
		return ""
	}
	for _, record := range a.book.List(true) {
		target, ok := changedProgramTarget(record)
		if ok && samePrograms(target.Program, program) {
			return record.ID
		}
	}
	return ""
}
