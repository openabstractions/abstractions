package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// unsettledStartFixture claims a start whose launch holds until its own
// time runs out or the test releases it.
func unsettledStartFixture(t *testing.T, waitLaunch bool, admission time.Duration) (*applicationsHost, string, *atomic.Int32, chan struct{}) {
	t.Helper()
	h, key, r, calls, _ := messagesStartProgressFixture(t)
	allowMessageStartFixture(t, h, key, r)
	h.messageStartSettings = func(context.Context, string) (messageStartSettings, error) {
		return messageStartSettings{Questions: true, Receiver: true, PerHour: 4}, nil
	}
	h.messageStartAdmission = admission
	release, launched := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release); h.messageStarts.wait() })
	h.directory.launchMessageStart = func(ctx context.Context, _ applicationMessageStartRequest, _ func(context.Context) error) error {
		if calls.Add(1) > 1 {
			return nil
		}
		close(launched)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	}
	if err := h.progressMessageStart(context.Background(), key, r); err != nil {
		t.Fatal(err)
	}
	if !waitLaunch {
		return h, key, calls, release
	}
	if deadline, ok := t.Deadline(); ok {
		select {
		case <-launched:
		case <-time.After(time.Until(deadline)):
			t.Fatal("the claimed start never launched")
		}
	} else {
		<-launched
	}
	return h, key, calls, release
}

// forgetRunningReceiver drops the directory's record of the started program,
// as a runtime restart does.
func forgetRunningReceiver(t *testing.T, h *applicationsHost) {
	t.Helper()
	if !h.directory.lock(context.Background()) {
		t.Fatal("lock")
	}
	delete(h.directory.attempts, "receiver")
	h.directory.unlock()
}

func pastRetry(t *testing.T, h *applicationsHost, key string) *messageRecord {
	t.Helper()
	current, err := h.messages.readRecord(context.Background(), key)
	if err != nil || current == nil || current.Start == nil || current.Start.State != "unknown" || current.Start.Again == 0 {
		t.Fatalf("the unsettled start has no retry time: %+v %v", current, err)
	}
	later := time.UnixMilli(current.Start.Again).Add(time.Second)
	h.messages.now = func() time.Time { return later }
	return current
}

// A start whose own time runs out records its outcome, and the next pass
// after its retry time starts the chat again.
func TestMessagesStartWhoseTimeRunsOutStartsAgain(t *testing.T) {
	// Admission fits in this bound; the held launch outlasts it.
	h, key, calls, _ := unsettledStartFixture(t, true, 2*time.Second)
	h.messageStarts.wait()
	h.messageStartAdmission = 0
	before := calls.Load()
	forgetRunningReceiver(t, h)
	current := pastRetry(t, h, key)
	if err := h.progressMessageStartSettled(context.Background(), key, current); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != before+1 {
		t.Fatal("the start whose time ran out was not started again", calls.Load())
	}
}

// The runtime stops while a claimed start runs: after the restart, the claim
// alone carries the retry time and the chat is started again.
func TestMessagesStartClaimedBeforeARuntimeStopStartsAgainAfterRestart(t *testing.T) {
	h, key, calls, _ := unsettledStartFixture(t, true, 0)
	forgetRunningReceiver(t, h)
	restarted := &applicationsHost{directory: h.directory, messages: h.messages, messageRights: h.messageRights, ctx: h.ctx, cancel: h.cancel, messageStartSettings: h.messageStartSettings}
	current := pastRetry(t, restarted, key)
	if err := restarted.progressMessageStartSettled(context.Background(), key, current); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatal("the claim left by the stopped runtime was not started again", calls.Load())
	}
}

// While the start task of this runtime still runs, its chat is never started
// a second time, even after the retry time.
func TestMessagesStartStillRunningIsNotStartedTwice(t *testing.T) {
	h, key, calls, _ := unsettledStartFixture(t, true, 0)
	forgetRunningReceiver(t, h)
	current := pastRetry(t, h, key)
	if err := h.progressMessageStart(context.Background(), key, current); err != nil && !errors.Is(err, errMessageStartLater) {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("a running start was started a second time", calls.Load())
	}
}
