package main

import (
	"context"
	"errors"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
)

// This private routing handle cannot be an application facet name. It selects
// the existing PROGRAM custody record; it creates no application projection.
const selfRegisteredProgramPrefix = "program:"

type programReviewQuestion struct {
	key, revision      string
	image              applicationV3Source
	verification       registration.Verification
	verificationReason string
}

func (target programReviewQuestion) matches(record registration.Registration, source applicationV3Source) bool {
	return record.Key == target.key && record.Revision == target.revision && source == target.image &&
		record.State == registration.StatePendingApproval && record.Verification == target.verification &&
		record.VerificationReason == target.verificationReason
}

func selfRegisteredProgramName(key string) string { return selfRegisteredProgramPrefix + key }

func (k *selfRegisteredQuestions) selfName(name string) string {
	if strings.HasPrefix(name, selfRegisteredProgramPrefix) {
		return name
	}
	if key, ok := k.d.programSelfName(name); ok {
		return selfRegisteredProgramName(key)
	}
	return name
}

func (k *selfRegisteredQuestions) selfEntry(name string) (wire.ApplicationDescriptor, selfMark, bool) {
	return k.selfEntryForReview(context.Background(), name, nil)
}

func (k *selfRegisteredQuestions) selfEntryForReview(ctx context.Context, name string, review *programReviewQuestion) (wire.ApplicationDescriptor, selfMark, bool) {
	name = k.selfName(name)
	key, program := strings.CutPrefix(name, selfRegisteredProgramPrefix)
	if !program {
		return k.d.selfEntry(name)
	}
	record, source, mark, ok := k.d.programSelfEntryContext(ctx, key)
	if !ok || review != nil && (!review.matches(record, source) || mark.Removing) {
		return wire.ApplicationDescriptor{}, selfMark{}, false
	}
	// Both display values come from held registration observations: the
	// product name, else the title of an application the program carries,
	// registered or still pending in this registration's own manifest.
	// selfRegisteredTitle reads the program's file stem when neither exists.
	title := record.ProductName
	for _, application := range record.Applications {
		if title != "" {
			break
		}
		title = k.d.applicationTitle(application.Name)
	}
	for _, facet := range record.Spec.Applications {
		if title != "" {
			break
		}
		if !appservice.ReservedApplicationTitle(facet.Manifest.Title) {
			title = k.d.displayTitleOf(wire.ApplicationDescriptor{Name: facet.Manifest.Name, Program: source.Program, Title: facet.Manifest.Title})
		}
	}
	return wire.ApplicationDescriptor{Name: source.Program, Program: source.Program, Title: title}, mark, true
}

func (k *selfRegisteredQuestions) selfEntries() map[string]selfMark {
	entries := k.d.selfEntries()
	for name := range entries {
		if k.selfName(name) != name {
			delete(entries, name)
		}
	}
	for key, mark := range k.d.programSelfEntries() {
		entries[selfRegisteredProgramName(key)] = mark
	}
	return entries
}

func (k *selfRegisteredQuestions) blockRegisterSelf(name, program string) error {
	if strings.HasPrefix(name, selfRegisteredProgramPrefix) {
		return k.a.rights.blockRegisterSelfBecause(program, "removed by the person from OpenAbstractions")
	}
	return k.a.rights.blockRegisterSelf(program)
}

func (k *selfRegisteredQuestions) setQuestion(name, program, question, revision string) bool {
	if key, ok := strings.CutPrefix(name, selfRegisteredProgramPrefix); ok {
		return k.d.setProgramQuestion(k.ctx, key, program, question, revision)
	}
	return k.d.setQuestionForRevision(k.ctx, name, program, question, revision)
}

func (k *selfRegisteredQuestions) keepOwned(name, program, question string) bool {
	if key, ok := strings.CutPrefix(name, selfRegisteredProgramPrefix); ok {
		return k.d.keepProgramOwned(k.ctx, key, program, question)
	}
	return k.d.keepOwned(k.ctx, name, program, question)
}

func (k *selfRegisteredQuestions) removeOwned(name, program string, answer asks.Record, block func() error) error {
	key, programRemoval := strings.CutPrefix(name, selfRegisteredProgramPrefix)
	if !programRemoval {
		return k.d.removeSelfRegistered(k.ctx, name, program, answer.ID, block)
	}
	if !k.programRemovalReady.Load() {
		return nil
	}
	k.mu.Lock()
	if k.removing[answer.ID] {
		k.mu.Unlock()
		return nil
	}
	k.removing[answer.ID] = true
	k.mu.Unlock()
	defer func() {
		k.mu.Lock()
		delete(k.removing, answer.ID)
		k.mu.Unlock()
	}()
	admit := func(ctx context.Context) error {
		found, err := k.a.book.WithApplicationRecordContext(ctx, answer.ID, func(current asks.Record, _ string, _ []string) error {
			if current.ID != answer.ID || !asks.IsSelfRegistered(current.Key) || current.Pending() ||
				current.Option != "remove" || current.AnsweredBy != asks.AnsweredByOperator ||
				!current.Answered.Equal(answer.Answered) {
				return errors.New("registration: exact person Remove answer unavailable")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if !found {
			return errors.New("registration: exact person Remove answer unavailable")
		}
		return nil
	}
	return k.d.removeProgramSelfRegistered(k.ctx, key, program, answer.ID, admit, block)
}
