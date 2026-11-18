package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-identity/clock"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	leasewire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/presenter"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

type popupLease struct {
	operator *askclient.Operator
	claim    leasewire.Lease
	shown    atomic.Bool
}

var errPopupLeaseBusy = errors.New("asks presentation slot is held")

type popupLeaseKey struct{}

type popupPresentation struct {
	lease  *popupLease
	cancel context.CancelFunc
}

// claimPopup uses the already resolved operator's exact endpoint and trust.
func claimPopup(ctx context.Context, operator *askclient.Operator, id string) (*popupLease, bool, error) {
	call, cancel := context.WithTimeout(ctx, trayCallBudget)
	defer cancel()
	claim, err := operator.PresenterContext(call).Claim(id)
	if err != nil {
		var service *leasewire.ServiceError
		return nil, errors.As(err, &service) && service.Code == leasewire.ServiceErrorCodeUnknownService, err
	}
	if claim.Outcome == leasewire.LeaseOutcomeBusy {
		return nil, false, errPopupLeaseBusy
	}
	if claim.Outcome == leasewire.LeaseOutcomeIdle {
		return nil, false, nil
	}
	if claim.Outcome != leasewire.LeaseOutcomeHeld || claim.ID == "" || claim.Token == "" ||
		!time.Now().Before(clock.DeadlineMs(claim.ExpiresMs)) || id != "" && claim.ID != id {
		return nil, false, fmt.Errorf("could not show the question: %v", claim.Outcome)
	}
	return &popupLease{operator: operator, claim: claim}, false, nil
}

func (l *popupLease) run(ctx context.Context, present func(context.Context) presentResult) presentResult {
	display, stop := context.WithCancel(ctx)
	defer stop()
	result := present(context.WithValue(display, popupLeaseKey{}, popupPresentation{l, stop}))
	release, cancel := context.WithTimeout(context.WithoutCancel(ctx), trayCallBudget)
	defer cancel()
	// A question whose window failed is on the Questions page now. It counts as
	// presented, so the next claim takes another question and the page opens
	// once for this one.
	failed := ctx.Err() == nil && result.Err != nil && (result.Outcome == presentUnavailable || result.Outcome == presentFailed)
	// An answer the person gave counts as shown even when the lease was lost
	// at the click: the question is not offered again while its answer runs.
	shown := l.shown.Load() || result.savePending()
	l.operator.PresenterContext(release).Release(l.claim.Token, failed || shown && result.Outcome != presentDeferred)
	return result
}

func (p *questionPresenter) askPopup(ctx context.Context, occurrence bookOccurrence) (string, error) {
	presentation, leased := ctx.Value(popupLeaseKey{}).(popupPresentation)
	if !leased {
		return p.surface.Ask(occurrence)
	}
	l := presentation.lease
	expires, expiresMs := clock.DeadlineMs(l.claim.ExpiresMs), l.claim.ExpiresMs
	if occurrence.ID() != l.claim.ID || !time.Now().Before(expires) || ctx.Err() != nil {
		return "", errPromptNotShown
	}
	screen, ok := p.surface.(interface {
		AskLeased(context.Context, bookOccurrence, func() bool, func()) (string, error)
	})
	if !ok {
		return "", errPromptNotShown
	}
	show, cancel := context.WithCancel(ctx)
	defer cancel()
	started := make(chan struct{})
	done := make(chan struct{})
	var lost atomic.Bool
	base := time.Now()
	var validThrough atomic.Int64
	validThrough.Store(int64(expires.Sub(base)))
	go func() {
		defer close(done)
		timer := time.NewTimer(time.Until(expires))
		defer timer.Stop()
		select {
		case <-show.Done():
			if ctx.Err() != nil {
				p.surface.Dismiss()
			}
			return
		case <-timer.C:
			lost.Store(true)
			presentation.cancel()
			p.surface.Dismiss()
			return
		case <-started:
		}
		for {
			renewAt := time.Until(expires) / 2
			timer.Reset(renewAt)
			select {
			case <-show.Done():
				if ctx.Err() != nil {
					p.surface.Dismiss()
				}
				return
			case <-timer.C:
			}
			call, finish := context.WithDeadline(show, expires)
			next, err := l.operator.PresenterContext(call).Renew(l.claim.Token)
			finish()
			if err != nil || next.Outcome != leasewire.LeaseOutcomeHeld || next.ID != l.claim.ID ||
				next.Token != l.claim.Token || !time.Now().Before(expires) || next.ExpiresMs <= expiresMs {
				if err == nil || show.Err() == nil || ctx.Err() != nil {
					lost.Store(true)
					presentation.cancel()
					p.surface.Dismiss()
				}
				return
			}
			expires, expiresMs = clock.DeadlineMs(next.ExpiresMs), next.ExpiresMs
			validThrough.Store(int64(expires.Sub(base)))
		}
	}()
	var start sync.Once
	watch := watchWindowHandoff(p.stalled, occurrence.ID(), expires)
	option, err := screen.AskLeased(show, occurrence, func() bool {
		watch.taken()
		call, finish := context.WithDeadline(show, clock.DeadlineMs(l.claim.ExpiresMs))
		defer finish()
		result, err := l.operator.PresenterContext(call).Start(l.claim.Token)
		return err == nil && result.Outcome == leasewire.LeaseOutcomeHeld && call.Err() == nil
	}, func() { watch.confirmed(); start.Do(func() { close(started) }) })
	watch.confirmed()
	cancel()
	<-done
	if lost.Load() || ctx.Err() != nil || int64(time.Since(base)) >= validThrough.Load() {
		return "", errPromptNotShown
	}
	if err == nil {
		select {
		case <-started:
			l.shown.Store(true)
		default:
			return "", errPromptNotShown
		}
	}
	return option, err
}

// leaseState is what one claim of the session's presentation slot found.
type leaseState int

const (
	// leaseIdle: nothing is presentable now.
	leaseIdle leaseState = iota
	// leaseBusy: another lease holds the session's slot.
	leaseBusy
	// leaseShown: the slot was held and its occurrence presented.
	leaseShown
	// leaseUnavailable: the runtime could not be reached or refused the claim.
	leaseUnavailable
)

// leaseStep is one claim of the session's presentation slot: its state, the
// occurrence it presented and that presentation's result.
type leaseStep struct {
	state    leaseState
	id       string
	result   presentResult
	operator *askclient.Operator
}

// presentLeasedQuestion claims the session's presentation slot for the next
// presentable occurrence and presents it under the lease.
func presentLeasedQuestion(ctx context.Context, p *questionPresenter) leaseStep {
	return presentLeasedQuestionFor(ctx, p, "")
}

// presentLeasedQuestionFor claims and presents the question id, or the
// Book's next automatic question when id is empty.
func presentLeasedQuestionFor(ctx context.Context, p *questionPresenter, id string) leaseStep {
	read, cancel := context.WithTimeout(ctx, trayCallBudget)
	operator, err := p.operator(read)
	cancel()
	if err != nil {
		return leaseStep{state: leaseUnavailable, result: presentResult{Outcome: presentUnavailable, Err: err}}
	}
	native, ok := operator.(*askclient.Operator)
	if !ok {
		return leaseStep{state: leaseUnavailable, result: presentResult{Outcome: presentUnavailable, Err: errors.New("asks presenter requires the local operator transport")}}
	}
	lease, legacy, err := claimPopup(ctx, native, id)
	switch {
	case errors.Is(err, errPopupLeaseBusy):
		return leaseStep{state: leaseBusy, operator: native}
	case legacy:
		return leaseStep{state: leaseUnavailable, operator: native, result: presentResult{Outcome: presentUnavailable, Err: fmt.Errorf("the runtime has no presenter@1: %w", err)}}
	case err != nil:
		return leaseStep{state: leaseUnavailable, operator: native, result: presentResult{Outcome: presentUnavailable, Err: err}}
	}
	noticeCtx, stop := context.WithTimeout(ctx, trayCallBudget)
	deliverPopupHold(noticeCtx, native)
	stop()
	if lease == nil {
		return leaseStep{state: leaseIdle, operator: native}
	}
	id = lease.claim.ID
	result := lease.run(ctx, func(ctx context.Context) presentResult {
		read, cancel := context.WithTimeout(ctx, trayCallBudget)
		defer cancel()
		bound := *p
		bound.operator = func(context.Context) (presenterOperator, error) { return native, nil }
		ordinary, err := native.ReadAttributedQuestionContext(read, id)
		if err != nil {
			return presentResult{Outcome: presentDeferred, Err: err}
		}
		record := ordinary.Question.Record
		if ordinary.Question.Outcome == askclient.OperatorQuestionOutcomeInvalid {
			permission, err := bound.permissionOperator(read)
			if err != nil {
				return presentResult{Outcome: presentDeferred, Err: err}
			}
			details, err := permission.ReadPermissionDetailsContext(read, id)
			if err != nil {
				return presentResult{Outcome: presentDeferred, Err: err}
			}
			record = details.Question.Question.Record
			if record != nil && record.Key != asksTypedPermissionKey {
				return presentResult{Outcome: presentDeferred}
			}
		}
		if record == nil || record.ID != id || record.Option != "" || !asks.AutomaticNativeQuestion(record.Key) {
			return presentResult{Outcome: presentDeferred}
		}
		return bound.present(ctx, *record)
	})
	return leaseStep{state: leaseShown, id: id, result: result, operator: native}
}

// awaitSlotRelease waits on presenter@1 ObserveLease until the session's
// slot is free or the named occurrence is no longer presentable. It returns
// the outcome and the slot cursor for the next wait.
func awaitSlotRelease(ctx context.Context, operator *askclient.Operator, id, cursor string) (leasewire.LeaseObservation, error) {
	observation, err := operator.ObserveLeaseContext(ctx, id, cursor, observeWaitMS(ctx))
	if err == nil && (observation.Outcome == leasewire.LeaseOutcomeUnavailable || observation.Outcome == leasewire.LeaseOutcomeForbidden ||
		observation.Outcome == leasewire.LeaseOutcomeInvalid) {
		err = fmt.Errorf("presentation slot observation: %v", observation.Outcome)
	}
	return observation, err
}

func beginPopupProviderCompletion(ctx context.Context, id string) (bool, error) {
	presentation, ok := ctx.Value(popupLeaseKey{}).(popupPresentation)
	if !ok {
		return false, nil
	}
	lease := presentation.lease
	if lease.claim.ID != id {
		return true, errProviderConnectionChanged
	}
	result, err := lease.operator.PresenterContext(ctx).BeginProviderCompletion(lease.claim.Token)
	if err != nil {
		return true, err
	}
	if result.Outcome != leasewire.LeaseOutcomeCompletion {
		return true, errProviderConnectionChanged
	}
	return true, nil
}

// The caller retains the native popup lock while the earlier service lease
// holds the session's slot; presenter@1 ObserveLease waits for its release.
// Recheck the exact occurrence before showing it.
func awaitHandedPopup(ctx context.Context, operator *askclient.Operator, original askclient.RecordMetadata, show func(context.Context) presentResult) presentResult {
	cursor := ""
	for {
		lease, legacy, err := claimPopup(ctx, operator, original.ID)
		if legacy && (original.Option == "" || original.Key != asks.SetupModelsKey) {
			return show(ctx)
		}
		if errors.Is(err, errPopupLeaseBusy) {
			observation, waitErr := awaitSlotRelease(ctx, operator, original.ID, cursor)
			if ctx.Err() != nil {
				return presentResult{Outcome: presentUnavailable, Err: ctx.Err()}
			}
			if waitErr != nil {
				return presentResult{Outcome: presentUnavailable, Err: waitErr}
			}
			cursor = observation.Next
			if observation.Outcome != leasewire.LeaseOutcomeStale {
				continue
			}
			// The occurrence is no longer presentable: the recheck reads
			// what became of it, and shows nothing.
			lease, err = nil, nil
		}
		if err != nil && !legacy {
			return presentResult{Outcome: presentUnavailable, Err: err}
		}
		recheck := func(ctx context.Context) presentResult {
			read, cancel := context.WithTimeout(ctx, trayCallBudget)
			defer cancel()
			current, err := operator.ReadAttributedQuestionContext(read, original.ID)
			q := current.Question
			if err != nil || q.Outcome != askclient.OperatorQuestionOutcomeFound || q.Record == nil ||
				!sameQuestionContent(original, *q.Record) {
				return presentResult{Outcome: presentUnavailable, Err: err}
			}
			if original.Key == asks.SetupModelsKey && q.Record.Option != "" && q.AnsweredBy != nil &&
				*q.AnsweredBy == askclient.AnswererOperator {
				// The parent re-reads and validates the recorded option and
				// retained plan facts via the existing no-option recovery path.
				return presentResult{Outcome: presentClosed}
			}
			if lease == nil {
				return presentResult{Outcome: presentUnavailable}
			}
			return show(ctx)
		}
		if lease != nil {
			return lease.run(ctx, recheck)
		}
		return recheck(ctx)
	}
}

func deliverPopupHold(ctx context.Context, native *askclient.Operator) {
	client := native.PresenterContext(ctx)
	notice, err := client.ReadHoldNotice()
	if err != nil || notice.Outcome != leasewire.LeaseOutcomeHeld || notice.Program == "" || notice.Token == "" {
		return
	}
	app := []rune(asks.AskerDisplay(notice.Program))
	if len(app) > 180 {
		app = app[:180]
	}
	n := presenterNotice{Title: "Questions paused", Body: string(app) + " is asking too often; its questions are paused.", Action: noticeReviewQuestions,
		Key: presenterNoticePrefix + "hold-" + notice.Token, ExpiresMs: notice.ExpiresMs}
	if err := postPresenterNotice(ctx, n); err != nil {
		slog.Warn("native question hold notice failed", "component", "native question hold notice", "cause", err)
		return
	}
	client.AckHoldNotice(notice.Token)
}
