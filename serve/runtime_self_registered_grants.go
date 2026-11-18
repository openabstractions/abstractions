package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// questionGrantsCurrent reports whether the list Allow would grant name now
// is the list its question showed. A manifest that does not read is not.
func (k *selfRegisteredQuestions) questionGrantsCurrent(entry questionGrantsEntry) bool {
	digest, err := k.d.questionGrantsDigest(k.ctx, entry.App, k.a.tierFacts)
	if err != nil || digest != entry.Digest {
		log.Printf("applications: the requests of %s read %s now and %s at its question (%v)", entry.App, digest, entry.Digest, err)
		return false
	}
	return true
}

// askAgainKey marks an ask that replaces an answered question.
type askAgainKey struct{}

// askAgainForChangedGrants answers an Allow whose list changed since its
// question: it grants nothing and asks the person again.
func (k *selfRegisteredQuestions) askAgainForChangedGrants(record asks.Record, name string) {
	log.Printf("applications: %s's requests changed since question %s, so Allow granted nothing and the question is asked again", name, record.ID)
	k.finishQuestionGrants(record.ID)
	if err := k.askWithReview(context.WithValue(k.ctx, askAgainKey{}, true), name, nil); err != nil {
		k.a.report(fmt.Errorf("asks: asking again about %s after its requests changed: %w", name, err))
	}
}

// finishQuestionGrants records that question id's Allow needs nothing more.
func (k *selfRegisteredQuestions) finishQuestionGrants(id string) {
	err := k.d.changeQuestionGrants(k.ctx, id, func(e questionGrantsEntry, ok bool) *questionGrantsEntry {
		if !ok {
			return nil
		}
		e.Done = true
		return &e
	})
	if err != nil {
		k.a.report(fmt.Errorf("applications: recording the end of question %s: %w", id, err))
	}
}

// grantAllowed carries out the person's Allow on name's question: Turn on
// grants the listed requests. The person's answer is the authority, and it
// is checked again right before the rights are written.
func (k *selfRegisteredQuestions) grantAllowed(record asks.Record, entry questionGrantsEntry) {
	name := entry.App
	if record.AnsweredBy != asks.AnsweredByOperator {
		log.Printf("applications: question %s about %s was answered by %q, so Allow granted nothing more", record.ID, name, record.AnsweredBy)
		k.finishQuestionGrants(record.ID)
		return
	}
	if k.d.allowTurnOn == nil {
		return
	}
	revision, ok := k.d.keptRevision(k.ctx, entry, record.ID)
	if !ok || !k.questionGrantsCurrent(entry) {
		log.Printf("applications: %s changed after question %s was answered, so Allow granted nothing", name, record.ID)
		k.finishQuestionGrants(record.ID)
		return
	}
	if err := k.questionShowedItsList(record, entry); err != nil {
		log.Printf("applications: question %s about %s does not match its recorded list (%v), so Allow granted nothing and the question is asked again", record.ID, name, err)
		k.finishQuestionGrants(record.ID)
		return
	}
	var retained []string
	if _, err := k.a.book.WithApplicationRecordContext(k.ctx, record.ID, func(_ asks.Record, _ string, ids []string) error {
		retained = slices.Clone(ids)
		return nil
	}); err != nil {
		log.Printf("applications: Allow on question %s could not read the Book (%v); the next start finishes it", record.ID, err)
		return
	}
	authorize := func() error {
		current, found, err := k.a.book.ApplicationRecord(record.ID)
		if err != nil || !found || current.Pending() || current.Option != "keep" || current.AnsweredBy != asks.AnsweredByOperator || current.Key != asks.SelfRegisteredKey {
			return errors.New("applications: the Allow answer is no longer recorded")
		}
		return k.ctx.Err()
	}
	ctx := context.WithValue(k.ctx, connectAnswerKey{}, connectAnswer{id: record.ID, retained: retained})
	result := k.d.allowTurnOn(ctx, name, revision, authorize)
	switch result.Outcome {
	case applications.ConnectOutcomeConflict:
		if result.Reason == "answered" {
			log.Printf("applications: Allow on question %s was already carried out", record.ID)
		} else {
			log.Printf("applications: Allow on question %s did not turn %s on (conflict %s)", record.ID, name, result.Reason)
		}
		k.finishQuestionGrants(record.ID)
	case applications.ConnectOutcomeApplied, applications.ConnectOutcomeUnchanged:
		log.Printf("applications: Allow on question %s turned %s on (%s)", record.ID, name, result.Outcome)
		k.finishQuestionGrants(record.ID)
	case applications.ConnectOutcomeUnavailable:
		log.Printf("applications: Allow on question %s could not turn %s on yet (%s); the next start finishes it", record.ID, name, result.Reason)
	default:
		log.Printf("applications: Allow on question %s did not turn %s on (%s %s)", record.ID, name, result.Outcome, result.Reason)
		k.finishQuestionGrants(record.ID)
	}
}

// finishAllowedAtStart carries out each recorded Allow that a stop left
// between the Keep and its grants, after rechecking all of it.
func (k *selfRegisteredQuestions) finishAllowedAtStart() {
	for id, entry := range k.d.pendingQuestionGrants() {
		record, found, err := k.a.book.ApplicationRecord(id)
		if err != nil || found && record.Pending() {
			continue
		}
		if !found || record.Option != "keep" || record.Key != asks.SelfRegisteredKey {
			k.finishQuestionGrants(id)
			continue
		}
		if k.d.connectRules == nil {
			return
		}
		if done, err := k.d.connectRules.policy.AppliedFirstUseAllowContext(k.ctx, id); err == nil && done {
			k.finishQuestionGrants(id)
			continue
		}
		log.Printf("applications: finishing the Allow on question %s about %s after a restart", id, entry.App)
		k.grantAllowed(record, entry)
	}
}

// questionShowedItsList checks that the text the person read renders from
// the list the index names, with the slots the question was asked with.
func (k *selfRegisteredQuestions) questionShowedItsList(record asks.Record, entry questionGrantsEntry) error {
	_, err := k.d.questionListShown(record, entry)
	return err
}

// questionListShown is the recorded list of a question when its text was
// rendered from that list.
func (d *applicationDirectory) questionListShown(record asks.Record, entry questionGrantsEntry) ([]questionGrant, error) {
	list, err := d.loadQuestionGrants(entry.Digest)
	if err != nil {
		return nil, err
	}
	if record.Content == nil {
		return nil, errors.New("the question kept no slots")
	}
	question, ok := asks.Find(record.Key)
	if !ok {
		return nil, errors.New("unknown question")
	}
	slots := maps.Clone(record.Content.Slots)
	slots["requests"], slots["purposes"] = questionGrantWords(list, slots["title"])
	text, err := question.Render(asks.Ask{Key: record.Key, Slots: slots})
	if err != nil {
		return nil, err
	}
	if text != record.Text {
		return nil, errors.New("the question's text differs from its list")
	}
	return list, nil
}
