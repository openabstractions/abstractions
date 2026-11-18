package main

import (
	"context"
	"errors"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

type observedPersonStopTree struct {
	*recordedTree
	waitContext chan<- context.Context
}

func (t observedPersonStopTree) WaitTree(ctx context.Context) error {
	t.waitContext <- ctx
	return t.recordedTree.WaitTree(ctx)
}

// After the record commits, a departing caller stops waiting. The running
// runtime still ends the turn and flushes the same stop's Activity row.
func TestMessageStartStopFinishesAfterCallerLeaves(t *testing.T) {
	h, key, r, calls, _ := messagesStartProgressFixture(t)
	owned := &ownedMessageStarts{d: h.directory}
	h.directory.messageStartOwned = owned
	sink := &messageAuditSink{}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	defer func() {
		h.cancel()
		h.personStops.Wait()
		h.messageAudit.close()
	}()
	if err := h.messages.updateMessageNotice(t.Context(), key, r.Token, func(current *messageRecord) {
		entry, err := h.messageAudit.prepare(current)
		if err != nil {
			t.Fatal(err)
		}
		current.Audit = entry
	}); err != nil {
		t.Fatal(err)
	}
	current, err := h.messages.readRecord(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	var target messageStartTurn
	h.directory.launchMessageStart = func(_ context.Context, request applicationMessageStartRequest, _ func(context.Context) error) error {
		calls.Add(1)
		target = messageStartTurn{message: request.Message, attempt: request.Attempt, expiresUnixMs: request.ExpiresUnixMs}
		return nil
	}
	allowMessageStartFixture(t, h, key, current)
	if err := h.progressMessageStartSettled(t.Context(), key, current); err != nil {
		t.Fatal(err)
	}
	if target.message == "" || target.attempt == "" || target.expiresUnixMs != r.ExpiresUnixMs {
		t.Fatal("the start carried no canonical identity")
	}

	// Hold the exact turn's session open while the caller still waits. The
	// regular check behaves as during a record read outage and sees no stop.
	wait, endWait := testWaitContext(t, t.Context())
	defer endWait()
	caller, leave := context.WithCancel(wait)
	defer leave()
	continueStop := make(chan struct{})
	lifetime, cancel := context.WithCancel(h.ctx)
	defer cancel()
	turn, release := owned.holdTurn(target, func(context.Context) error { return nil }, cancel)
	other, cancelOther := context.WithCancel(h.ctx)
	defer cancelOther()
	decoy := target
	decoy.attempt = "other-attempt"
	_, releaseOther := owned.holdTurn(decoy, func(context.Context) error {
		return errors.New("unrelated turn cannot be continued")
	}, cancelOther)
	defer releaseOther()
	checking := make(chan context.Context, 2)
	tree := &recordedTree{ended: make(chan struct{})}
	close(tree.ended)
	launch := newOwnedLaunch(observedPersonStopTree{recordedTree: tree, waitContext: checking})
	defer launch.drop()
	owned.attachLaunch(turn, launch)
	closed := make(chan struct{})
	go func() {
		<-lifetime.Done()
		select {
		case <-continueStop:
		case <-h.ctx.Done():
		}
		close(closed)
		release()
	}()

	reply := make(chan msg.StopResult, 1)
	go func() { reply <- h.stopMessageStartForPerson(caller, r.ID) }()
	select {
	case <-lifetime.Done():
	case got := <-reply:
		t.Fatal("the runtime answered without cancelling the exact turn", got)
	case <-wait.Done():
		t.Fatal("the stop did not cancel its exact turn")
	}
	select {
	case got := <-reply:
		t.Fatal("a live caller was answered before the turn settled", got)
	default:
	}
	leave()
	select {
	case got := <-reply:
		if got.Outcome != msg.OutcomeUnavailable || got.Reason != "" {
			t.Fatal("the departed caller received a completed Stop", got)
		}
	case <-wait.Done():
		t.Fatal("the departed caller stayed joined to the blocked continuation")
	}
	if other.Err() != nil {
		t.Fatal("the person stopped an unrelated turn", other.Err())
	}
	close(continueStop)
	select {
	case owner := <-checking:
		if _, bounded := owner.Deadline(); bounded || owner.Err() != nil {
			t.Fatal("the turn settlement did not use the unbounded runtime lifetime", owner.Err())
		}
	case <-wait.Done():
		t.Fatal("the departed caller's launch did not settle")
	}
	done := make(chan struct{})
	go func() { h.personStops.Wait(); close(done) }()
	select {
	case <-done:
	case <-wait.Done():
		t.Fatal("the runtime did not finish its committed stop")
	}
	select {
	case <-closed:
	default:
		t.Fatal("the runtime finished the stop while its turn was still running")
	}
	stored, err := h.messages.readRecord(t.Context(), key)
	if err != nil || stored == nil || stored.Start == nil {
		t.Fatal(stored, err)
	}
	if stored.Start.State != messageStartStopped || !stored.Start.AuditDone {
		t.Fatal("the stop's Activity row was not flushed", *stored.Start)
	}
	stoppedRow := false
	for _, record := range sink.records {
		stoppedRow = stoppedRow || record.Attrs["message_id"] == r.ID+":start" && record.Attrs["outcome"] == "receiver_start_stopped"
	}
	if !stoppedRow {
		t.Fatal("no Activity row for the stop")
	}
}
