package main

import (
	"context"
	"errors"
	"fmt"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"log/slog"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"

	"github.com/openabstractions/abstraction-facade/go/grants"

	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// closedError is a fixed diagnostic sentence without data; it is its own
// error class (grants.PermissionErrorClass).
type closedError string

func (e closedError) Error() string      { return string(e) }
func (e closedError) ErrorClass() string { return string(e) }

// classedError names its class and keeps its cause, whose text may carry
// data, out of that class.
type classedError struct {
	class string
	cause error
}

func (e classedError) Error() string      { return e.class + ": " + e.cause.Error() }
func (e classedError) Unwrap() error      { return e.cause }
func (e classedError) ErrorClass() string { return e.class }

// useLogs gives the runtime's Asks its diagnostic record sink.
func (a *runtimeAsks) useLogs(sink logstore.Sink) {
	if a != nil {
		a.logs = sink
		a.logQuestions(sink)
	}
}

// pinPermissionEdit reports the policy change after the Book pin returns.
// A panicking edit still unwinds the Book pin before running the report.
// subjects are the programs the edit grants to; each is prepared before the
// deferral (rights.DecisionPolicy.PreparePublisherContext).
func (a *runtimeAsks) pinPermissionEdit(ctx context.Context, id string, subjects []rwire.Subject, use func(context.Context, asks.Record, string, []string) error) (bool, error) {
	return a.pinPreparedPermissionEdit(ctx, id, subjects, nil, use)
}

// Prepared holds outlive the Book pin and end before the deferred report.
func (a *runtimeAsks) pinPreparedPermissionEdit(ctx context.Context, id string, subjects []rwire.Subject, release func(), use func(context.Context, asks.Record, string, []string) error) (unsaved bool, err error) {
	policy := a.rights.policy
	for _, subject := range subjects {
		if ctx, err = policy.PreparePublisherContext(ctx, subject); err != nil {
			if release != nil {
				release()
			}
			return false, err
		}
	}
	ctx, report := policy.DeferOnChange(ctx)
	defer func() {
		if reportErr := report(); reportErr != nil {
			err = errors.Join(err, reportErr)
		}
		unsaved = policy.DeferredUnsaved(ctx)
	}()
	if release != nil {
		defer release()
	}
	_, err = a.book.WithApplicationRecordContext(ctx, id, func(record asks.Record, scope string, retained []string) error {
		return use(ctx, record, scope, retained)
	})
	return
}

// allowNotSaved is a save attempt that failed. A conflict is a stale
// revision its caller relists and retries; the Allow stays for that retry.
func allowNotSaved(outcome rwire.PolicyEditOutcome, err error) bool {
	return err != nil || outcome != rwire.PolicyEditOutcomeApplied && outcome != rwire.PolicyEditOutcomeConflict
}

// releaseUnsavedAllow applies the owner's rule for an Allow whose permission
// could not be saved (2026-11-09): the answer is not consent that stands.
// The Book releases it, the asker reads not permitted, and its next request
// asks afresh. It is released on the first save that fails other than by a
// stale revision; no retry runs first. Rights' completion receipts decide
// what was saved; an Allow with a receipt stays. The operator must still be admitted. It reports
// whether the answer was released.
func (a *runtimeAsks) releaseUnsavedAllow(id string, by rwire.Subject, outcome string, cause error, authorize func() error) bool {
	return a.releasePermissionAllow(id, by, outcome, cause, authorize, false)
}

func (a *runtimeAsks) releasePermissionAllow(id string, by rwire.Subject, outcome string, cause error, authorize func() error, recheckOperator bool) bool {
	return a.releaseAllow(id, by, outcome, cause, authorize, recheckOperator, false)
}

// releaseAllow releases an answered operator Allow without a receipt. A
// superseded Allow logs at info and tells nobody; any other release warns
// "Permission not saved", and the window or Panel that sees it gives the
// person the one notice.
func (a *runtimeAsks) releaseAllow(id string, by rwire.Subject, outcome string, cause error, authorize func() error, recheckOperator, superseded bool) bool {
	if a == nil || a.book == nil || a.rights == nil || a.rights.policy == nil || by.Account != a.rights.owner || authorize == nil {
		return false
	}
	if authorize() != nil {
		return false
	}

	// Read under the Book lock: a recheck that saved this Allow meanwhile
	// left its receipt, and the Allow stays.
	released, err := a.book.ReleaseUnsavedAllow(id, func() (bool, error) {
		if recheckOperator {
			if err := authorize(); err != nil {
				return true, err
			}
		}
		if typed, err := a.rights.policy.AppliedPermissionEffect(id); err != nil || typed {
			return true, err
		}
		return a.rights.policy.AppliedFirstUseAllow(id)
	})
	if err != nil {
		a.reportPermission(fmt.Errorf("permission Allow %s not released: %v", id, err))
		return false
	}
	if !released {
		return false
	}
	if superseded {
		slog.Info("asks: a recorded Allow was released: a later decision replaced it", "question_id", id, "check", outcome)
		return true
	}
	if a.logs != nil {
		attrs := map[string]string{"permission.stage": "effect", "permission.outcome": outcome, "question.id": id, "question.outcome": "not_applied"}
		if class := grants.PermissionErrorClass(cause); class != "" {
			attrs["permission.error"] = class
		}
		if err := a.logs.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(time.Now()), Level: logstore.LevelWarn, Msg: "Permission not saved", Attrs: attrs}); err != nil {
			a.reportPermission(err)
		}
	}
	return true
}
