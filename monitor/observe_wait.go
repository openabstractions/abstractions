package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"errors"
	"fmt"

	askclient "github.com/openabstractions/abstraction-asks/go/client"
	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// questionChanges is operator@1 Observe (ASK-O18); tests replace the operator.
type questionChanges func(ctx context.Context, cursor string, waitMS int64) (asksapi.OccurrenceChangePage, error)

// resolvePanelQuestionChanges binds the asks operator's Observe; its client
// extends each call's budget by the call's own wait.
var resolvePanelQuestionChanges = func(ctx context.Context) (questionChanges, error) {
	operator, err := panelMachine().ResolveAsksOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return operator.ObserveContext, nil
}

// awaitPanelQuestionAnswer waits on the asks operator's changes until the
// question id leaves pending or ctx ends.
func awaitPanelQuestionAnswer(ctx context.Context, id string) error {
	observe, err := resolvePanelQuestionChanges(ctx)
	if err != nil {
		return err
	}
	return awaitQuestionAnswer(ctx, observe, id)
}

// awaitQuestionAnswer follows the operator's changes (ASK-O18) until the
// question id is answered, enforced, withdrawn or expired. The first read
// uses the empty cursor, which returns every pending occurrence: a question
// absent from it is no longer pending, and the wait ends at once. Each later
// read passes the cursor the previous one returned and waits until the
// caller's deadline. A gap restarts from the empty cursor.
func awaitQuestionAnswer(ctx context.Context, observe questionChanges, id string) error {
	if id == "" {
		return errors.New("the question to wait for has no id")
	}
	cursor := ""
	var err error
	for {
		wait := int64(0)
		if cursor != "" {
			if wait, err = followWaitMS(ctx); err != nil {
				return err
			}
		}
		var page asksapi.OccurrenceChangePage
		page, err = observe(ctx, cursor, wait)
		if err != nil {
			return err
		}
		switch page.Outcome {
		case askclient.OperatorPageOutcomeGap:
			cursor = ""
			continue
		case askclient.OperatorPageOutcomePage:
		default:
			return fmt.Errorf("asks observation %s", page.Outcome)
		}
		pending := cursor != ""
		for _, change := range page.Changes {
			if change.ID == id {
				pending = change.State == asksapi.OccurrenceStatePending
			}
		}
		if !pending {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		cursor = page.Next
	}
}

// followApplications reads the directory and then waits on its Observe with
// the cursor each page returns, until done accepts a page or ctx ends. The
// first read uses the empty cursor, which answers at once. Each later read
// waits until the caller's deadline. A stale page is a fresh snapshot of a
// restarted runtime and is read like any other.
func followApplications(ctx context.Context, apps setupApplications, done func(fwire.ApplicationPage) bool) error {
	cursor := ""
	var err error
	for {
		wait := int64(0)
		if cursor != "" {
			if wait, err = followWaitMS(ctx); err != nil {
				return err
			}
		}
		var page fwire.ApplicationPage
		page, err = apps.Observe(ctx, cursor, wait)
		if err != nil {
			return err
		}
		if page.Outcome != fwire.ApplicationOutcomePage && page.Outcome != fwire.ApplicationOutcomeStale {
			return fmt.Errorf("applications observation %s", page.Outcome)
		}
		if done(page) {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if page.Cursor == "" {
			return errors.New("applications observation carries no cursor")
		}
		cursor = page.Cursor
	}
}

// followQuestionChanges runs check now and again after every change the asks
// operator observes (ASK-O18), until check reports done or an error, or ctx
// ends. The cursor is taken before the first check, so a change landing
// during it wakes the next wait. A gap is a change too.
func followQuestionChanges(ctx context.Context, observe questionChanges, check func(context.Context) (bool, error)) error {
	page, err := observe(ctx, "", 0)
	if err != nil {
		return err
	}
	if page.Outcome != askclient.OperatorPageOutcomePage {
		return fmt.Errorf("asks observation %s", page.Outcome)
	}
	cursor := page.Next
	for {
		done, err := check(ctx)
		if err != nil || done {
			return err
		}
		for {
			wait, err := followWaitMS(ctx)
			if err != nil {
				return err
			}
			page, err = observe(ctx, cursor, wait)
			if err != nil {
				return err
			}
			if page.Outcome == askclient.OperatorPageOutcomeGap {
				if page, err = observe(ctx, "", 0); err != nil {
					return err
				}
				if page.Outcome != askclient.OperatorPageOutcomePage {
					return fmt.Errorf("asks observation %s", page.Outcome)
				}
				cursor = page.Next
				break
			}
			if page.Outcome != askclient.OperatorPageOutcomePage {
				return fmt.Errorf("asks observation %s", page.Outcome)
			}
			cursor = page.Next
			if len(page.Changes) > 0 {
				break
			}
		}
	}
}

// followWaitMS is the wait for a follow's next observe call. A follow whose
// remaining time rounds to no wait waits out that last millisecond and ends
// with ctx's own error, so callers that read ctx.Err() see it; it never polls
// with a zero wait.
func followWaitMS(ctx context.Context) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if wait := observeWaitMS(ctx); wait > 0 {
		return wait, nil
	}
	<-ctx.Done()
	return 0, ctx.Err()
}
