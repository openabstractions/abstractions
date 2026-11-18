package main

import (
	"context"
	"errors"

	"encoding/hex"
	"log/slog"
	"path/filepath"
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
		var err error
		if title, err = a.rights.applications.applicationTitleForProgram(ctx, subject.Program); err != nil {
			slog.Warn("runtime: a changed app's registered title could not be read; it reads by its file name", "program", subject.Program, "error", err)
		}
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
	// A Not now stands for the ordinary pause before the program is asked
	// about again, whichever image it has now.
	for _, record := range a.book.List(false) {
		target, ok := changedProgramTarget(record)
		if ok && samePrograms(target.Program, subject.Program) && record.AnsweredBy == asks.AnsweredByOperator &&
			record.Option == "not_now" && time.Since(record.Answered) < firstUseRefuseInterval {
			return true
		}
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
	facts := asks.ProgramReviewFacts{Targets: []asks.ProgramReviewTarget{target}}
	// A signed place names who made the approved program and who signed the
	// one there now. The same
	// maker is never "someone else": its script runner swapped in is named
	// by its product, else its file name, and any other same-maker change
	// names nobody (amendments 11 and 14).
	pinned := now.PinnedMaker
	if made, ok := rights.MakerOf(pinned); ok {
		signed, signedOK := rights.MakerOf(now.Maker)
		switch {
		case !signedOK:
			facts.MadeBy = made.Name()
		case !rights.SameMaker(pinned, now.Maker):
			facts.MadeBy, facts.NowSignedBy = made.Name(), signed.Name()
		case now.RunsScripts:
			facts.MadeBy, facts.NewProduct = made.Name(), now.Product
			if facts.NewProduct == "" {
				facts.NewProduct = filepath.Base(subject.Program)
			}
		}
	}
	slots, err := asks.ProgramReviewSlots(facts)
	if err != nil && facts.MadeBy != "" {
		// A name the question cannot carry leaves the line it had before.
		slog.Warn("asks: the changed program's signer names do not fit the question; it is asked without them", "program", subject.Program, "error", err)
		facts.MadeBy, facts.NowSignedBy, facts.NewProduct = "", "", ""
		slots, err = asks.ProgramReviewSlots(facts)
	}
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

// releaseChangedProgram gives back a claim whose answer was not written, so
// the answer the person gives in the question's window applies.
func (a *runtimeAsks) releaseChangedProgram(id string) {
	a.changedMu.Lock()
	defer a.changedMu.Unlock()
	if active := a.changedReviews[id]; active != nil {
		active.applying = false
	}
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
	// Allow is the one answer that writes. Not now, a closed window and an
	// expired question leave the rights state as it is.
	if record.Pending() || record.AnsweredBy != asks.AnsweredByOperator || record.Option != "keep" {
		return
	}
	target, ok := changedProgramTarget(record)
	if !ok || !a.claimChangedProgram(record.ID, target) {
		return
	}
	a.allowChangedProgram(ctx, target, true)
}

// allowChangedProgram moves the pin of target's program to its new image,
// keeping every permit and Block. With follow, the app's Connect record and
// enrollment follow that image. It reports whether the pin moved.
func (a *runtimeAsks) allowChangedProgram(ctx context.Context, target asks.ProgramReviewTarget, follow bool) bool {
	subject := rwire.Subject{Account: a.rights.owner, Program: target.Program}
	changed, err := a.rights.policy.ResolveChangedProgram(ctx, subject, target.Revision, target.Image)
	if err != nil {
		slog.Warn("asks: changed program answer was not applied", "program", target.Program, "error", err)
		return false
	}
	if !changed {
		return false
	}
	if d := a.rights.applications; d != nil && follow {
		if err := d.followAllowedImage(ctx, target.Program, target.Image); err != nil {
			slog.Warn("asks: the allowed program's enrollment did not follow its image", "program", target.Program, "error", err)
		}
	}
	return true
}

// allowStandingChangedProgram applies the person's Connect of program at
// image as the Allow of a changed-program question that stands for it, open,
// answered Not now, or answered Allow while the pin still names another
// image: the person's Allow is recorded first, then the pin moves to image
// and every permit and Block stays. It reports whether such a question stood;
// the caller reads the pin to learn whether it moved.
func (a *runtimeAsks) allowStandingChangedProgram(ctx context.Context, program, image string, authorize func() error) bool {
	if a == nil || a.book == nil || a.rights == nil || a.rights.policy == nil || program == "" || image == "" {
		return false
	}
	var standing *asks.ProgramReviewTarget
	id, option := "", ""
	for _, record := range append(a.book.List(true), a.book.List(false)...) {
		target, ok := changedProgramTarget(record)
		if !ok || !samePrograms(target.Program, program) || !strings.EqualFold(target.Image, image) {
			continue
		}
		if record.Pending() || record.AnsweredBy == asks.AnsweredByOperator && (record.Option == "not_now" || record.Option == "keep") {
			standing, id, option = &target, record.ID, record.Option
			if record.Pending() {
				option = ""
			}
			break
		}
	}
	if standing == nil || authorize == nil || authorize() != nil {
		return false
	}
	// A tracked open question is claimed, so its answer applies nothing
	// here. The recorded Allow lets the program's next registration finish
	// a move that a stop interrupted. The Connect writes its own receipt and
	// enrollment at image, so the enrollment takes the Connect's new revision.
	claimed := a.claimChangedProgram(id, *standing)
	var err error
	switch option {
	case "":
		var outcome string
		_, outcome, err = a.book.AnswerApplicationScopedAuthorized(id, "keep", func(asks.Record, string) error { return authorize() })
		if err == nil && outcome != "answered" {
			err = errors.New("asks: the question answered " + outcome)
		}
	case "not_now":
		var kept bool
		kept, err = a.book.KeepProgramReviewAuthorized(id, authorize)
		if err == nil && !kept {
			err = errors.New("asks: the question keeps its earlier answer")
		}
	}
	if err != nil {
		// The question stays the person's to answer in its window.
		if claimed {
			a.releaseChangedProgram(id)
		}
		slog.Warn("asks: the person's Allow of the changed program was not recorded", "program", program, "question", id, "error", err)
		return true
	}
	if changedProgramPinFails != nil {
		if err := changedProgramPinFails(); err != nil {
			slog.Warn("asks: the person's Allow of the changed program was not applied", "program", program, "question", id, "error", err)
			return true
		}
	}
	a.allowChangedProgram(ctx, *standing, false)
	return true
}

// changedProgramPinFails, when set, fails the pin move of a Connect's Allow.
var changedProgramPinFails func() error

// changedProgramKept reports whether the person answered Allow to the
// changed-program question about program at image.
func (a *runtimeAsks) changedProgramKept(program, image string) bool {
	if a == nil || a.book == nil || program == "" || image == "" {
		return false
	}
	for _, record := range a.book.List(false) {
		target, ok := changedProgramTarget(record)
		if ok && record.AnsweredBy == asks.AnsweredByOperator && record.Option == "keep" &&
			samePrograms(target.Program, program) && strings.EqualFold(target.Image, image) {
			return true
		}
	}
	return false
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

// retireChangedProgram closes the open changed-program questions about
// program at image, after the person connected exactly that image. A late
// answer finds no pending question, and no question about the same program
// and image is raised again for this change.
func (a *runtimeAsks) retireChangedProgram(program, image string) {
	if a == nil || a.book == nil || program == "" || image == "" {
		return
	}
	a.changedMu.Lock()
	defer a.changedMu.Unlock()
	for id, review := range a.changedReviews {
		if samePrograms(review.target.Program, program) && strings.EqualFold(review.target.Image, image) && !review.applying {
			delete(a.changedReviews, id)
		}
	}
	for _, record := range a.book.List(true) {
		target, ok := changedProgramTarget(record)
		if !ok || !samePrograms(target.Program, program) || !strings.EqualFold(target.Image, image) {
			continue
		}
		if _, err := a.book.WithdrawProgramReview(record.ID); err != nil {
			slog.Warn("asks: the changed program question stays open after the Connect", "program", program, "question", record.ID, "error", err)
		}
	}
}

// bindChangedProgram makes a the changed-program questions of r: rights asks
// through it, and the directory reads the person's answers from it.
func (a *runtimeAsks) bindChangedProgram(r *runtimeRights) {
	r.policy.AskChangedProgram = a.askChangedProgram
	r.changedProgramKept = a.changedProgramKept
	r.changedProgramStands = a.changedProgramStands
}

// changedProgramStands reports whether a changed-program question about
// program at image stands: open, answered Not now, or answered Allow. A
// Connect or Turn on of that image then applies the question's Allow.
func (a *runtimeAsks) changedProgramStands(program, image string) bool {
	if a == nil || a.book == nil || program == "" || image == "" {
		return false
	}
	for _, record := range append(a.book.List(true), a.book.List(false)...) {
		target, ok := changedProgramTarget(record)
		if !ok || !samePrograms(target.Program, program) || !strings.EqualFold(target.Image, image) {
			continue
		}
		if record.Pending() || record.AnsweredBy == asks.AnsweredByOperator && (record.Option == "not_now" || record.Option == "keep") {
			return true
		}
	}
	return false
}

