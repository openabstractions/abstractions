package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	facade "github.com/openabstractions/abstraction-facade/go"
)

// This is the ordinary branch of the existing native presenter. The public
// operator owns attribution, authority and terminal outcomes (ASK-O9).
// Application labels have no permission effect and never enter grants.
type presenterChoiceOperator interface {
	ListAllChoicesContext(context.Context) ([]asksapi.ChoiceRecord, error)
	ReadChoiceContext(context.Context, string) (asksapi.ChoiceRead, error)
	AnswerChoiceContext(context.Context, string, string) (asksapi.ChoiceDecision, error)
	DismissChoiceContext(context.Context, string) (asksapi.ChoiceDecision, error)
}

func defaultPresenterChoices(ctx context.Context) (presenterChoiceOperator, error) {
	return panelMachine().ResolveAsksOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
}

func (p *questionPresenter) choiceOperator(ctx context.Context) (presenterChoiceOperator, error) {
	if p.choices != nil {
		return p.choices(ctx)
	}
	return defaultPresenterChoices(ctx)
}

func ordinaryUnsupported(err error) bool {
	var service *askclient.ServiceError
	return errors.As(err, &service) && service.Code == askclient.ServiceErrorCodeUnknownMethod
}

func (p *questionPresenter) choiceTime() time.Time {
	if p.choiceNow != nil {
		return p.choiceNow()
	}
	return time.Now()
}

func choicePendingAt(record asksapi.ChoiceRecord, now time.Time) bool {
	return record.State == asksapi.ChoiceStatePending && record.Answer == nil &&
		now.UnixMilli() < record.Request.PendingUntilMs && now.UnixMilli() < record.Request.RequestRef.ReplayUntilMs
}

// Every field exposed by the service is frozen. Display projections and option
// labels never substitute for the original request or recorded attribution.
func sameChoiceContent(a, b asksapi.ChoiceRecord) bool {
	return a.ID == b.ID && a.Asker == b.Asker && a.AskedMs == b.AskedMs &&
		a.Request.RequestRef == b.Request.RequestRef && a.Request.Title == b.Request.Title &&
		a.Request.PendingUntilMs == b.Request.PendingUntilMs && slices.Equal(a.Request.Options, b.Request.Options) &&
		a.Publisher == b.Publisher && a.PublisherTrusted == b.PublisherTrusted &&
		a.ProgramDescription == b.ProgramDescription && a.ProgramOriginalName == b.ProgramOriginalName
}

func cloneChoiceRecord(record asksapi.ChoiceRecord) asksapi.ChoiceRecord {
	record.Request.Options = slices.Clone(record.Request.Options)
	if record.Answer != nil {
		answer := *record.Answer
		record.Answer = &answer
	}
	return record
}

type choicePresentResult struct {
	Outcome         presentOutcome
	Decision        asksapi.ChoiceDecision
	Err             error
	Unsupported     bool
	ClosedElsewhere bool
}

func (p *questionPresenter) readShownChoice(ctx context.Context, shown asksapi.ChoiceRecord) (asksapi.ChoiceRecord, choicePresentResult) {
	ctx, cancel := context.WithTimeout(ctx, p.callBudget())
	defer cancel()
	return p.readChoiceNow(ctx, shown)
}

// readChoiceNow is readShownChoice within ctx alone.
func (p *questionPresenter) readChoiceNow(ctx context.Context, shown asksapi.ChoiceRecord) (asksapi.ChoiceRecord, choicePresentResult) {
	operator, err := p.choiceOperator(ctx)
	if err != nil {
		return asksapi.ChoiceRecord{}, choicePresentResult{Outcome: presentUnavailable, Err: err}
	}
	read, err := operator.ReadChoiceContext(ctx, shown.ID)
	if err != nil {
		return asksapi.ChoiceRecord{}, choicePresentResult{Outcome: presentUnavailable, Err: err, Unsupported: ordinaryUnsupported(err)}
	}
	if read.Outcome == askclient.OperatorQuestionOutcomeUnknown {
		return asksapi.ChoiceRecord{}, choicePresentResult{Outcome: presentStale, ClosedElsewhere: true}
	}
	if read.Outcome != askclient.OperatorQuestionOutcomeFound || read.Record == nil {
		return asksapi.ChoiceRecord{}, choicePresentResult{Outcome: presentUnavailable}
	}
	if !asks.ValidChoiceRecord(*read.Record) {
		return asksapi.ChoiceRecord{}, choicePresentResult{Outcome: presentUnavailable, Err: errors.New("invalid ordinary record")}
	}
	if !choicePendingAt(*read.Record, p.choiceTime()) || !sameChoiceContent(shown, *read.Record) {
		return asksapi.ChoiceRecord{}, choicePresentResult{Outcome: presentStale, ClosedElsewhere: true}
	}
	return cloneChoiceRecord(*read.Record), choicePresentResult{Outcome: presentAnswered}
}

func (p *questionPresenter) presentChoice(ctx context.Context, listed asksapi.ChoiceRecord) choicePresentResult {
	if !p.session.Unlocked() {
		return choicePresentResult{Outcome: presentDeferred}
	}
	revision := p.session.Revision()
	feed, watched := p.choiceFeed(ctx)
	shown, checked := p.readShownChoice(ctx, listed)
	if checked.Outcome != presentAnswered {
		return checked
	}
	if p.session.Revision() != revision || !p.session.Unlocked() {
		return choicePresentResult{Outcome: presentDeferred}
	}
	watchCtx, stop := context.WithCancel(ctx)
	var watching sync.WaitGroup
	var stale bool
	var mu sync.Mutex
	watching.Add(1)
	go func() {
		defer watching.Done()
		if p.watchChoice(watchCtx, feed, watched, shown) {
			mu.Lock()
			stale = true
			mu.Unlock()
			p.surface.Dismiss()
		}
	}()
	occurrence, err := choiceOccurrence(shown, trayChoiceView(shown, machineProgramTitler(ctx)))
	if err != nil {
		stop()
		watching.Wait()
		return choicePresentResult{Outcome: presentFailed, Err: err}
	}
	option, err := p.surface.Ask(occurrence)
	stop()
	watching.Wait()
	if p.session.Revision() != revision || !p.session.Unlocked() || errors.Is(err, errPromptNotShown) {
		return choicePresentResult{Outcome: presentDeferred}
	}
	if err != nil {
		return choicePresentResult{Outcome: presentFailed, Err: err}
	}
	mu.Lock()
	interrupted := stale
	mu.Unlock()
	if interrupted {
		return choicePresentResult{Outcome: presentStale, ClosedElsewhere: true}
	}
	if option != "" && !slices.ContainsFunc(shown.Request.Options, func(c asksapi.ChoiceOption) bool { return c.ID == option }) {
		return choicePresentResult{Outcome: presentStale}
	}
	return p.decideChoice(ctx, shown, option, revision)
}

// decideChoice sends the person's choice within ctx alone: the person's
// answer has no time limit of the presenter's. A call that was cut off, or
// a runtime that could not read or write its book, waits for the runtime
// and reads the choice again; a choice the runtime recorded while its reply
// was lost ends as answered.
func (p *questionPresenter) decideChoice(ctx context.Context, shown asksapi.ChoiceRecord, option string, revision uint64) choicePresentResult {
	sent := false
	return retryAnswerCall(ctx, p.session, shown.ID, func() (choicePresentResult, bool, error) {
		if sent {
			if recorded, ok := p.recordedChoice(ctx, shown, option); ok {
				return recorded, false, nil
			}
		}
		result := p.decideChoiceOnce(ctx, shown, option, revision)
		sent = sent || result.Outcome == presentAnswered
		return result, choiceRetries(result), result.Err
	})
}

// choiceRetries reports a choice that ended on a call the runtime did not
// answer: the read or the answer was cut off, or the runtime could not read
// or write its book.
func choiceRetries(result choicePresentResult) bool {
	switch result.Outcome {
	case presentUnavailable:
		return result.Err == nil || callCutOff(result.Err)
	case presentAnswered:
		if result.Err != nil {
			return callCutOff(result.Err)
		}
		return result.Decision.Outcome == asksapi.ChoiceDecisionOutcomeUnavailable
	}
	return false
}

// recordedChoice reports the person's option already on record for shown,
// as when an earlier attempt's reply was lost.
func (p *questionPresenter) recordedChoice(ctx context.Context, shown asksapi.ChoiceRecord, option string) (choicePresentResult, bool) {
	operator, err := p.choiceOperator(ctx)
	if err != nil {
		return choicePresentResult{}, false
	}
	read, err := operator.ReadChoiceContext(ctx, shown.ID)
	if err != nil || read.Outcome != askclient.OperatorQuestionOutcomeFound || read.Record == nil || !sameChoiceContent(shown, *read.Record) {
		return choicePresentResult{}, false
	}
	outcome := asksapi.ChoiceDecisionOutcomeAnswered
	switch {
	case option == "" && read.Record.State == asksapi.ChoiceStateDismissed:
		outcome = asksapi.ChoiceDecisionOutcomeDismissed
	case option == "" || read.Record.State != asksapi.ChoiceStateAnswered || read.Record.Answer == nil || read.Record.Answer.Option != option:
		return choicePresentResult{}, false
	}
	record := cloneChoiceRecord(*read.Record)
	return choicePresentResult{Outcome: presentAnswered, Decision: asksapi.ChoiceDecision{Outcome: outcome, Record: &record}}, true
}

// decideChoiceOnce makes one attempt at sending the person's choice.
func (p *questionPresenter) decideChoiceOnce(ctx context.Context, shown asksapi.ChoiceRecord, option string, revision uint64) choicePresentResult {
	if _, checked := p.readChoiceNow(ctx, shown); checked.Outcome != presentAnswered {
		return checked
	}
	operator, err := p.choiceOperator(ctx)
	if err != nil {
		return choicePresentResult{Outcome: presentUnavailable, Err: err}
	}
	if p.session.Revision() != revision || !p.session.Unlocked() {
		return choicePresentResult{Outcome: presentDeferred}
	}
	if !choicePendingAt(shown, p.choiceTime()) {
		return choicePresentResult{Outcome: presentStale}
	}
	var decision asksapi.ChoiceDecision
	if option == "" {
		decision, err = operator.DismissChoiceContext(ctx, shown.ID)
	} else {
		decision, err = operator.AnswerChoiceContext(ctx, shown.ID, option)
	}
	return choicePresentResult{Outcome: presentAnswered, Decision: decision, Err: err, Unsupported: ordinaryUnsupported(err)}
}

// choiceFeed reads operator@1's change feed position for a choice about to
// be read and shown. ok is false when the operator offers no feed.
func (p *questionPresenter) choiceFeed(ctx context.Context) (occurrenceFeed, bool) {
	read, cancel := context.WithTimeout(ctx, p.callBudget())
	operator, err := p.choiceOperator(read)
	cancel()
	if err != nil {
		return occurrenceFeed{}, false
	}
	return startOccurrenceFeed(ctx, observerOf(operator), p.callBudget())
}

// watchChoice reports true once the shown choice is no longer pending as
// shown: at its pending deadline, or on a change to it that the re-read
// confirms. Without a feed it closes at the deadline only.
func (p *questionPresenter) watchChoice(ctx context.Context, feed occurrenceFeed, watched bool, shown asksapi.ChoiceRecord) bool {
	deadline, stop := context.WithTimeout(ctx, max(time.Duration(shown.Request.PendingUntilMs-p.choiceTime().UnixMilli())*time.Millisecond, 0))
	defer stop()
	for {
		if !watched || !feed.next(deadline, shown.ID, p.session) {
			<-deadline.Done()
			return ctx.Err() == nil
		}
		if !choicePendingAt(shown, p.choiceTime()) {
			return true
		}
		_, checked := p.readShownChoice(ctx, shown)
		if ctx.Err() == nil && checked.Outcome == presentStale {
			return true
		}
	}
}

func trayChoiceView(record asksapi.ChoiceRecord, names *programTitler) trayQuestionPresentation {
	publisher := trayPublisher{Trusted: record.PublisherTrusted, Subject: record.Publisher,
		Description: record.ProgramDescription, OriginalName: record.ProgramOriginalName, Names: names, Prompt: true}
	// Architect popup ruling 2026-11-10, row 19: the app's own question as
	// the heading, "From <App>." and the inline publisher line as the body.
	content := "From " + programDisplayName(publisher, record.Asker) + "."
	if line := promptPublisherSummary(publisher); line != "" {
		content += "\n" + line
	}
	details := []string{promptPublisherDetail(publisher), "Closing this window dismisses the request without choosing.", "", "Request: " + record.ID, "Requester recorded by the service: " + record.Asker,
		"Title supplied by the app: " + record.Request.Title, "Key: " + record.Request.RequestRef.Key,
		fmt.Sprintf("Asked (Unix ms): %d", record.AskedMs),
		fmt.Sprintf("Pending until (Unix ms): %d", record.Request.PendingUntilMs),
		fmt.Sprintf("Replay until (Unix ms): %d", record.Request.RequestRef.ReplayUntilMs),
		"Recorded publisher: " + record.Publisher, fmt.Sprintf("Publisher trusted: %t", record.PublisherTrusted),
		"Recorded description: " + record.ProgramDescription, "Recorded original name: " + record.ProgramOriginalName}
	choices := make([]trayQuestionChoice, len(record.Request.Options))
	for i, option := range record.Request.Options {
		choices[i] = trayQuestionChoice{Label: option.Label, Option: option.ID}
		details = append(details, "Option "+option.ID+": "+option.Label)
	}
	return trayQuestionPresentation{presentation: asks.PresentationForApplicationChoice(), Title: popupTitle, Instruction: record.Request.Title,
		Content: content, Details: strings.Join(details, "\n"), Choices: choices, AppChoice: true,
		Level: promptLevelFor(promptEvidence{Program: record.Asker, Publisher: publisher})}
}

// Separate typed listing keeps old operators and permission record shapes
// compatible. Only an explicit unknown_method means unsupported ordinary UI.
func listPresenterChoices(ctx context.Context, operator presenterChoiceOperator) ([]asksapi.ChoiceRecord, error) {
	return presenterList(operator.ListAllChoicesContext(ctx))
}

func pollChoices(ctx context.Context, p *questionPresenter, announcer *trayAnnouncer) ([]asksapi.ChoiceRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, trayCallBudget)
	defer cancel()
	operator, err := p.choiceOperator(ctx)
	if err != nil {
		return nil, err
	}
	records, err := listPresenterChoices(ctx, operator)
	if err != nil {
		return nil, err
	}
	if announcer.choicesSeen == nil {
		announcer.choicesSeen = map[string]bool{}
	}
	var fresh []asksapi.ChoiceRecord
	for _, record := range records {
		if !choicePendingAt(record, p.choiceTime()) || announcer.choicesSeen[record.ID] {
			continue
		}
		announcer.choicesSeen[record.ID] = true
		fresh = append(fresh, cloneChoiceRecord(record))
	}
	return fresh, nil
}
