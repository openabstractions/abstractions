package main

import (
	"context"
	"errors"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// ReadForPerson is the native Panel's administrative exception. Agent inbox
// ownership and pair grants authorize none of this operator-only disclosure.
func (r *messagesReceiver) ReadForPerson(id string) (msg.Page, error) {
	empty := func(outcome msg.Outcome) (msg.Page, error) { return messageEmptyPage(outcome), nil }
	if len(id) == 0 || len(id) > 128 {
		return empty(msg.OutcomeInvalid)
	}
	check, release, outcome := r.personOperator()
	if outcome != msg.OutcomePage {
		return empty(outcome)
	}
	defer release()
	if outcome := check(); outcome != msg.OutcomePage {
		return empty(outcome)
	}
	store := r.host.messages
	record, key, err := store.readByID(r.ctx, id)
	if err != nil {
		return empty(msg.OutcomeUnavailable)
	}
	page := messageEmptyPage(msg.OutcomePage)
	if record != nil && record.Forward == nil && record.ExpiresUnixMs > store.now().UnixMilli() {
		state, err := store.currentState(r.ctx, key, record)
		if err != nil {
			return empty(msg.OutcomeUnavailable)
		}
		message, err := messageRecordView(record, state)
		if err != nil {
			return empty(msg.OutcomeUnavailable)
		}
		page.Messages = append(page.Messages, message)
	}
	if outcome := check(); outcome != msg.OutcomePage {
		return empty(outcome)
	}
	if record != nil && record.ExpiresUnixMs <= store.now().UnixMilli() {
		return empty(msg.OutcomePage)
	}
	return page, nil
}

// StopForPerson is the native Panel operator's stop for one woken turn, under
// the same operator check as ReadForPerson (VISION 2026-10-31: Activity can
// stop a running woken turn as well as revoke the direction).
func (r *messagesReceiver) StopForPerson(id string) (msg.StopResult, error) {
	if len(id) == 0 || len(id) > 128 {
		return msg.StopResult{Outcome: msg.OutcomeInvalid}, nil
	}
	check, release, outcome := r.personOperator()
	if outcome != msg.OutcomePage {
		return msg.StopResult{Outcome: outcome}, nil
	}
	defer release()
	if outcome := check(); outcome != msg.OutcomePage {
		return msg.StopResult{Outcome: outcome}, nil
	}
	return r.host.stopMessageStartForPerson(r.ctx, id), nil
}

// personOperator retains the calling process and returns the check that it is
// still the native Panel operator in the runtime account. Remote receiving has
// no call and is forbidden.
func (r *messagesReceiver) personOperator() (func() msg.Outcome, func(), msg.Outcome) {
	if r.host == nil || r.host.directory == nil || r.host.messages == nil {
		return nil, nil, msg.OutcomeUnavailable
	}
	if r.call == nil || r.remote != nil {
		return nil, nil, msg.OutcomeForbidden
	}
	return r.host.directory.retainPersonOperator(r.ctx, r.call)
}

func (d *applicationDirectory) retainPersonOperator(ctx context.Context, call *listen.FramedCall) (func() msg.Outcome, func(), msg.Outcome) {
	if d == nil {
		return nil, nil, msg.OutcomeUnavailable
	}
	if call == nil {
		return nil, nil, msg.OutcomeForbidden
	}
	pin, err := call.RetainProcess()
	if err != nil {
		return nil, nil, msg.OutcomeForbidden
	}
	var admitted rights.Subject
	check := func() msg.Outcome {
		if ctx.Err() != nil {
			return msg.OutcomeUnavailable
		}
		peer, subject, _, _, err := nativeInboxPeer(pin, d.now())
		if err != nil || subject.Account != d.owner || d.connectPeer == nil || !d.connectPeer(ctx, peer) {
			return msg.OutcomeForbidden
		}
		if admitted.Account != "" && subject != admitted {
			return msg.OutcomeForbidden
		}
		admitted = subject
		outcome := d.agentOperator(ctx, subject)
		if outcome == wire.ApplicationOutcomeApplied {
			return msg.OutcomePage
		}
		if outcome == wire.ApplicationOutcomeUnavailable {
			return msg.OutcomeUnavailable
		}
		return msg.OutcomeForbidden
	}
	return check, func() { pin.Close() }, msg.OutcomePage
}

// stopMessageStartForPerson durably marks the start one question woke as
// stopped. A running turn is decided again, cancelled and closed before a
// successful reply. A pending start never dispatches. Activity records the stop.
// It withdraws no permit and changes no message.
// messageStopRunsInApp is the stop refusal for a turn the receiving app runs
// in its own process. A Panel of 0.9.0 or 0.9.1 preview 4 knows the reason
// only as runs_in_codex: it shows its general "couldn't confirm" line for this
// word, and the message record stays as it was.
const messageStopRunsInApp = "runs_in_app"

func (h *applicationsHost) stopMessageStartForPerson(ctx context.Context, id string) msg.StopResult {
	store := h.messages
	record, key, err := store.readByID(ctx, id)
	if err != nil {
		return msg.StopResult{Outcome: msg.OutcomeUnavailable}
	}
	running := func(r *messageRecord) bool {
		return r != nil && r.Start != nil && (r.Start.State == "unknown" || r.Start.State == "ready")
	}
	if !running(record) {
		return msg.StopResult{Outcome: msg.OutcomeConflict, Reason: "not_running"}
	}
	if record.Start.Delivery == messageStartDesktopQueue {
		// The turn runs in the receiving app's own process, not in OA's.
		return msg.StopResult{Outcome: msg.OutcomeConflict, Reason: messageStopRunsInApp}
	}
	if !h.beginPersonStop() {
		return msg.StopResult{Outcome: msg.OutcomeUnavailable}
	}
	continued := false
	defer func() {
		if !continued {
			h.personStops.Done()
		}
	}()
	token := record.Token
	target := messageStartTurn{message: key + ":" + token, attempt: record.Start.Attempt, expiresUnixMs: record.ExpiresUnixMs}
	proposed, desktop := false, false
	writeErr := store.updateMessageNotice(ctx, key, token, func(current *messageRecord) {
		if !running(current) || current.Start.Attempt != target.attempt {
			return
		}
		if current.Start.Delivery == messageStartDesktopQueue {
			desktop = true
			return
		}
		current.Start.State, current.Start.AuditDone = messageStartStopped, false
		proposed = true
	})
	if !proposed {
		if writeErr != nil {
			return msg.StopResult{Outcome: msg.OutcomeUnavailable}
		}
		if desktop {
			return msg.StopResult{Outcome: msg.OutcomeConflict, Reason: messageStopRunsInApp}
		}
		return msg.StopResult{Outcome: msg.OutcomeConflict, Reason: "not_running"}
	}
	// Only the continuation of the committed stop moves to the host lifetime.
	// It takes no caller proof or authority to make another edit.
	finished := make(chan error, 1)
	continued = true
	go func() {
		defer h.personStops.Done()
		finished <- h.finishPersonStop(key, token, target, writeErr != nil)
	}()
	if writeErr != nil {
		return msg.StopResult{Outcome: msg.OutcomeUnavailable}
	}
	select {
	case <-ctx.Done():
		return msg.StopResult{Outcome: msg.OutcomeUnavailable}
	case err := <-finished:
		if err != nil || ctx.Err() != nil {
			return msg.StopResult{Outcome: msg.OutcomeUnavailable}
		}
	}
	return msg.StopResult{Outcome: msg.OutcomePage, Reason: "stopped"}
}

func (h *applicationsHost) beginPersonStop() bool {
	h.personStopMu.Lock()
	defer h.personStopMu.Unlock()
	if h.ctx == nil || h.ctx.Err() != nil {
		return false
	}
	h.personStops.Add(1)
	return true
}

func (h *applicationsHost) finishPersonStop(key, token string, target messageStartTurn, readBack bool) error {
	ctx := h.ctx
	if readBack {
		// A filesystem error can follow replacement. A matching stopped row
		// is the only evidence that now authorizes settling this attempt.
		current, err := h.messages.readRecord(ctx, key)
		if err != nil {
			if ctx.Err() == nil && h.report != nil {
				h.report(err)
			}
			return err
		}
		if current == nil || current.Token != token || current.Start == nil || current.Start.Attempt != target.attempt ||
			current.Start.State != messageStartStopped || current.Start.Delivery == messageStartDesktopQueue {
			return nil
		}
	}
	var turnErr error
	if h.directory != nil {
		turnErr = h.directory.messageStartOwned.stopTurn(ctx, target)
	}
	current, auditErr := h.messages.readRecord(ctx, key)
	if auditErr == nil && current != nil && current.Token == token && current.Start != nil && current.Start.Attempt == target.attempt {
		auditErr = h.flushMessageStartAudit(ctx, key, current)
	}
	if err := errors.Join(turnErr, auditErr); err != nil && ctx.Err() == nil && h.report != nil {
		h.report(err)
	}
	// Progress can retry a pending audit receipt. A failed turn check cannot
	// confirm to the caller that the running turn ended.
	return errors.Join(turnErr, ctx.Err())
}
