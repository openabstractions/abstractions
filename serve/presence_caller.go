package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Announce, Withdraw, InboxOpen and InboxOpenChat derive their caller through
// one classifier (ruling 2026-11-28, 1). A fact the runtime could not read for
// this call answers unavailable, which grants nothing and decides nothing: a
// fresh call may read it. An established fact the runtime does not accept
// answers forbidden. F53: one forbidden answer from a failed session lookup
// parked a Codex helper for 5.4 hours.

// Caller facts the runtime may fail to read for one call. They name the log
// line, never a path or a value.
const (
	callerFactBinding        = "binding"
	callerFactProcess        = "process"
	callerFactSubject        = "subject"
	callerFactCallerSession  = "caller session"
	callerFactRuntimeSession = "runtime session"
)

// presenceCallerUnread is a caller fact the runtime could not read for this
// call. The method answers unavailable.
type presenceCallerUnread struct {
	fact  string
	cause error
}

func (e *presenceCallerUnread) Error() string {
	if e.cause == nil {
		return "caller " + e.fact + " unread"
	}
	return "caller " + e.fact + " unread: " + e.cause.Error()
}
func (e *presenceCallerUnread) Unwrap() error { return e.cause }

func callerUnread(fact string, cause error) error {
	return &presenceCallerUnread{fact: fact, cause: cause}
}

// errPresenceCallerRefused is an established caller fact the runtime does not
// accept: another account, another desktop session or a program that cannot
// be named.
var errPresenceCallerRefused = errors.New("caller refused")

// Reason words of a refused caller, answered with forbidden.
const (
	callerAnotherAccount = "caller:another_account"
	callerAnotherSession = "caller:another_session"
	callerNoSessionFact  = "caller:no_session_fact"
	callerLowIntegrity   = "caller:low_integrity"
	callerNoProgram      = "caller:no_program"
	callerNoAccount      = "caller:no_account"
	callerNoBinding      = "caller:no_binding"
	callerSandboxed      = "caller:sandboxed"
	// appNotTurnedOn: the caller's app is on this computer and not turned on
	// in this account.
	appNotTurnedOn = "app:not_turned_on"
)

// presenceCallerRefusal is a refused caller fact with its reason word. It is
// errPresenceCallerRefused.
type presenceCallerRefusal struct {
	reason string
	cause  error
}

func (e *presenceCallerRefusal) Error() string {
	if e.cause == nil {
		return errPresenceCallerRefused.Error() + ": " + e.reason
	}
	return errPresenceCallerRefused.Error() + ": " + e.reason + ": " + e.cause.Error()
}
func (e *presenceCallerRefusal) Is(target error) bool { return target == errPresenceCallerRefused }
func (e *presenceCallerRefusal) Unwrap() error        { return e.cause }

func callerRefused(reason string, cause error) error {
	return &presenceCallerRefusal{reason: reason, cause: cause}
}

// presenceCallerReason is the reason word of a refused caller. The
// classifier's refusals each name one; a bare errPresenceCallerRefused,
// which only an account mismatch elsewhere returns, reads as another
// account, so a forbidden answer always carries a word.
func presenceCallerReason(err error) string {
	var refusal *presenceCallerRefusal
	if errors.As(err, &refusal) {
		return refusal.reason
	}
	return callerAnotherAccount
}

// presenceCallerOutcome is the refusal word for a classifier error.
func presenceCallerOutcome(err error) string {
	var unread *presenceCallerUnread
	if errors.As(err, &unread) {
		return "unavailable"
	}
	return "forbidden"
}

// bindingReadFailure classifies a failed read of the call's binding: a
// transport that never binds a peer is refused, and every other failure
// (closed, gone, moved, binding age) is unread.
func bindingReadFailure(err error) error {
	if errors.Is(err, identity.ErrNoBinding) {
		return callerRefused(callerNoBinding, err)
	}
	return callerUnread(callerFactBinding, err)
}

// subjectReadFailure classifies a failed subject derivation.
func subjectReadFailure(err error) error {
	switch {
	case errors.Is(err, identity.ErrLowIntegrity):
		return callerRefused(callerLowIntegrity, err)
	case errors.Is(err, identity.ErrNoProgram):
		return callerRefused(callerNoProgram, err)
	case errors.Is(err, identity.ErrNoAccount):
		return callerRefused(callerNoAccount, err)
	case errors.Is(err, identity.ErrNoBinding):
		return callerRefused(callerNoBinding, err)
	}
	// ErrNotProven and every failure no rule names: the proof could not be
	// read to the level this method needs this time.
	return callerUnread(callerFactSubject, err)
}

// sessionReadFailure classifies a session fact that is not the runtime's own.
func sessionReadFailure(state applicationSessionState) error {
	switch state {
	case sessionSame:
		return nil
	case sessionUnreadCaller:
		return callerUnread(callerFactCallerSession, nil)
	case sessionUnreadRuntime:
		return callerUnread(callerFactRuntimeSession, nil)
	case sessionOther:
		return callerRefused(callerAnotherSession, nil)
	case sessionSandboxed:
		return callerRefused(callerSandboxed, nil)
	}
	return callerRefused(callerNoSessionFact, nil)
}

// presenceCaller derives the subject and desktop session of an Applications
// presence call: Announce and Withdraw. recheck confirms the binding again
// after the subject is read.
func presenceCaller(ctx context.Context, peer *identity.Peer, peerErr error, recheck func() error, owner string) (rights.Subject, string, error) {
	if err := ctx.Err(); err != nil {
		return rights.Subject{}, "", callerUnread(callerFactBinding, err)
	}
	if peerErr != nil {
		return rights.Subject{}, "", bindingReadFailure(peerErr)
	}
	if peer == nil {
		return rights.Subject{}, "", callerUnread(callerFactBinding, net.ErrClosed)
	}
	subject, err := credservice.SubjectFromPeer(peer)
	if err != nil {
		return rights.Subject{}, "", subjectReadFailure(err)
	}
	if subject.Account != owner {
		return rights.Subject{}, "", callerRefused(callerAnotherAccount, nil)
	}
	session, state := applicationSessionOf(peer)
	if err := sessionReadFailure(state); err != nil {
		return rights.Subject{}, "", err
	}
	if recheck != nil {
		if err := recheck(); err != nil {
			return rights.Subject{}, "", bindingReadFailure(err)
		}
	}
	return rights.Subject{Account: subject.Account, Program: subject.Program}, session, nil
}

// callerUnreadLog limits the host log to one line a minute per unread fact.
type callerUnreadLog struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// reportUnreadCaller writes one host log line naming the fact a presence
// call could not read, at most once a minute per fact.
func (h *applicationsHost) reportUnreadCaller(method string, err error) {
	var unread *presenceCallerUnread
	if h == nil || h.report == nil || !errors.As(err, &unread) {
		return
	}
	now := time.Now()
	h.unreadCaller.mu.Lock()
	if h.unreadCaller.last == nil {
		h.unreadCaller.last = map[string]time.Time{}
	}
	if last, ok := h.unreadCaller.last[unread.fact]; ok && now.Sub(last) < time.Minute {
		h.unreadCaller.mu.Unlock()
		return
	}
	h.unreadCaller.last[unread.fact] = now
	h.unreadCaller.mu.Unlock()
	h.report(fmt.Errorf("applications: %s answered unavailable: the caller's %s could not be read", method, unread.fact))
}
