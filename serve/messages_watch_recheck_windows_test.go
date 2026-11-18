//go:build windows

package main

import (
	"context"
	"errors"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// A probe with no source deadline isolates the store gate's change signal.
func mailboxGateSignal(t *testing.T, f *messagesObserveRun) (publish func(), done <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.run.ctx, 5*time.Second)
	t.Cleanup(cancel)
	read := make(chan struct{})
	published := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		first := true
		outcome, err := f.store.gate.Wait(ctx, 30*time.Second, watch.Probe{
			Read: func() (bool, error) {
				if first {
					first = false
					close(read)
					return false, nil
				}
				select {
				case <-published:
					return true, nil
				default:
					return false, nil
				}
			},
			Recheck: func() error { return nil },
		})
		if outcome != watch.Answered && err == nil {
			err = errors.New("mailbox gate did not signal")
		}
		result <- err
	}()
	select {
	case <-read:
	case <-ctx.Done():
		t.Fatal("mailbox gate did not arm")
	}
	return func() { close(published) }, result
}

func mailboxTestNote(f *messagesObserveRun, name string) msg.SendResult {
	actor := messageActor{
		Account: f.otherSubject.Account, Program: f.otherProgram,
		ObservedProgram: f.otherSubject.Program, Application: "other-agent", Context: "source",
	}
	return f.store.accept(f.run.ctx, actor, f.selfProgram, msg.SendRequest{
		To: "app:native-agent", Context: name, Kind: msg.KindNote,
		Body: "gate test", IdempotencyKey: name, ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli(),
	}, false, "")
}

func TestMessagesParkedWaitSignalsCommittedMessageDespiteUnknownReceipt(t *testing.T) {
	for _, tt := range []struct {
		name string
		want msg.Outcome
	}{
		{"sent receipt", msg.OutcomeSent},
		{"unknown receipt", msg.OutcomeUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := messagesObserveFixture(t)
			w := mailboxBaselineWaits(t, f, 1, msg.ViewBody)[0]
			w.snapshot(t)
			if tt.want == msg.OutcomeUnknown {
				f.store.boundary = func(point string) error {
					if point == "index_published" {
						return errors.New("interrupt sender receipt after durable commit")
					}
					return nil
				}
			}
			result := w.start(watch.WithParkedWait(f.run.ctx, time.Time{}))
			mailboxBaselineAdmitted(t, f, 1)
			if sent := mailboxTestNote(f, w.name); sent.Outcome != tt.want {
				t.Fatal(sent)
			}
			got := mailboxBaselineReceive(t, result)
			page := got.page
			if got.err != nil || page.Outcome != msg.OutcomePage || len(page.Messages) != 1 || page.Messages[0].Body != "gate test" {
				t.Fatal(page, got.err)
			}
		})
	}
}

func TestMessagesWaitSignalsRightsAndInboxChanges(t *testing.T) {
	f := messagesObserveFixture(t)
	w := mailboxBaselineWaits(t, f, 1, msg.ViewBody)[0]
	t.Cleanup(f.reader.host.followMessageChanges(f.run.ctx))
	publish, signal := mailboxGateSignal(t, f)
	publish()
	if err := f.reader.host.messageRights.policy.Set(f.otherSubject, ActionApplicationMessage, "app:native-agent", false); err != nil {
		t.Fatal(err)
	}
	if err := <-signal; err != nil {
		t.Fatal(err)
	}

	w.snapshot(t)
	result := w.start(f.run.ctx)
	mailboxBaselineAdmitted(t, f, 1)
	publish, signal = mailboxGateSignal(t, f)
	publish()
	if changed := f.run.d.withdrawInSession(f.run.ctx, f.self, nativeBaselineSession(t, f), "native-agent", w.instance); changed.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(changed)
	}
	if err := <-signal; err != nil {
		t.Fatal(err)
	}
	page := mailboxBaselineReceive(t, result).page
	if page.Outcome != msg.OutcomeForbidden || len(page.Messages) != 0 {
		t.Fatal(page)
	}
}

func TestMessagesParkedWaitUsesRealExpiryAndEndsOnLostAdmission(t *testing.T) {
	t.Run("header expiry", func(t *testing.T) {
		f := messagesObserveFixture(t)
		f.store.now = time.Now
		w := mailboxBaselineWaits(t, f, 1, msg.ViewHeaders)[0]
		actor := messageActor{
			Account: f.otherSubject.Account, Program: f.otherProgram,
			ObservedProgram: f.otherSubject.Program, Application: "other-agent", Context: "source",
		}
		const expiryWindow = 2 * time.Second
		expires := time.Now().Add(expiryWindow).Truncate(time.Millisecond)
		sent := f.store.accept(f.run.ctx, actor, f.selfProgram, msg.SendRequest{
			To: "app:native-agent", Context: w.name, Kind: msg.KindNote,
			Body: "expires while parked", IdempotencyKey: w.name, ExpiresUnixMs: expires.UnixMilli(),
		}, false, "")
		if sent.Outcome != msg.OutcomeSent {
			t.Fatal(sent)
		}
		before, err := w.receiver.Wait("", w.name, msg.ViewHeaders, "", "", 0)
		if err != nil || before.Outcome != msg.OutcomePage || len(before.Headers) != 1 {
			t.Fatal(before, err)
		}
		w.revision = before.Revision
		result := w.start(watch.WithParkedWait(f.run.ctx, time.Time{}))
		mailboxBaselineAdmitted(t, f, 1)
		answer := mailboxBaselineReceive(t, result)
		if answer.err != nil || answer.at.Before(expires) || answer.page.Outcome != msg.OutcomePage ||
			answer.page.Revision == before.Revision || len(answer.page.Headers) != 0 {
			t.Fatal(answer)
		}
	})

	t.Run("body ownership", func(t *testing.T) {
		f := messagesObserveFixture(t)
		t.Cleanup(f.reader.host.followMessageChanges(f.run.ctx))
		w := mailboxBaselineWaits(t, f, 1, msg.ViewBody)[0]
		w.snapshot(t)
		result := w.start(watch.WithParkedWait(f.run.ctx, time.Time{}))
		mailboxBaselineAdmitted(t, f, 1)
		changed := f.run.d.withdrawInSession(f.run.ctx, f.self, nativeBaselineSession(t, f), "native-agent", w.instance)
		if changed.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(changed)
		}
		answer := mailboxBaselineReceive(t, result)
		if answer.err != nil || answer.page.Outcome != msg.OutcomeForbidden || len(answer.page.Messages) != 0 {
			t.Fatal(answer)
		}
	})

	t.Run("failed watch admission", func(t *testing.T) {
		f := messagesObserveFixture(t)
		w := mailboxBaselineWaits(t, f, 1, msg.ViewHeaders)[0]
		w.snapshot(t)
		h := f.reader.host
		h.messageWatchMu.Lock()
		h.messageWatches = make(map[*nativeMessageWatch]struct{})
		for range 64 {
			h.messageWatches[&nativeMessageWatch{ctx: f.run.ctx}] = struct{}{}
		}
		h.messageWatchMu.Unlock()
		answer := mailboxBaselineReceive(t, w.start(watch.WithParkedWait(f.run.ctx, time.Time{})))
		if answer.err != nil || answer.page.Outcome != msg.OutcomeUnavailable || f.store.gate.Waiting() != 0 {
			t.Fatal(answer, f.store.gate.Waiting())
		}
	})
}

// This retains the real fixture proof and supplies a short deadline for
// the same check that enforces a native signature evidence lifetime.
type mailboxExpiryPin struct {
	nativeInboxPeerCapture
	close func() error
	until time.Time
}

func (p mailboxExpiryPin) EvidenceValidUntil() time.Time { return p.until }
func (p mailboxExpiryPin) Close() error                  { return p.close() }

func TestMessagesParkedHeadersWakesAtRetainedEvidenceExpiry(t *testing.T) {
	const evidenceWindow = 2 * time.Second
	for _, tt := range []struct {
		name   string
		parked bool
		wait   time.Duration
	}{
		{name: "parked", parked: true, wait: watch.MaxWait},
		{name: "ordinary", wait: 2 * evidenceWindow},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := messagesObserveFixture(t)
			f.run.d.now = time.Now
			w := mailboxBaselineWaits(t, f, 1, msg.ViewHeaders)[0]
			if sent := mailboxTestNote(f, w.name); sent.Outcome != msg.OutcomeSent {
				t.Fatal(sent)
			}
			before, err := w.receiver.Wait("", w.name, msg.ViewHeaders, "", "", 0)
			if err != nil || before.Outcome != msg.OutcomePage || len(before.Headers) != 1 {
				t.Fatal(before, err)
			}
			ctx, cancel := context.WithCancel(f.run.ctx)
			receiver := *w.receiver
			receiver.ctx = ctx
			if tt.parked {
				receiver.ctx = watch.WithParkedWait(ctx, time.Time{})
			}
			observer, outcome := receiver.messageObserver(w.name)
			if observer == nil {
				cancel()
				t.Fatal(outcome)
			}
			start := time.Now()
			until := start.Add(evidenceWindow)
			proof := observer.pin
			observer.pin = mailboxExpiryPin{nativeInboxPeerCapture: proof, close: proof.Close, until: until}
			done, joined := make(chan mailboxBaselineResult, 1), make(chan struct{})
			go func() {
				defer close(joined)
				page := receiver.waitOnHeaders(observer, before.Revision, tt.wait)
				done <- mailboxBaselineResult{page: page, at: time.Now()}
			}()
			defer func() { cancel(); <-joined }()
			mailboxBaselineAdmitted(t, f, 1)
			result := mailboxBaselineReceive(t, done)
			earliest := until
			if !tt.parked {
				earliest = start.Add(tt.wait)
			}
			if result.at.Before(earliest) || result.page.Outcome != msg.OutcomeUnavailable ||
				result.page.Revision != "" || result.page.Wake != "" || len(result.page.Headers) != 0 ||
				len(result.page.Messages) != 0 || f.store.gate.Waiting() != 0 {
				t.Fatalf("expired proof returned %v at %s, earliest %s", result.page, result.at, earliest)
			}
		})
	}
}

func nativeBaselineSession(t *testing.T, f *messagesObserveRun) string {
	t.Helper()
	pin, err := f.reader.call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	_, _, session, _, err := nativeInboxPeer(pin, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return session
}

// heldObservationWindow is the observer's shortened evidence lifetime below;
// the parked wait stays idle for twice that span after it.
const heldObservationWindow = 300 * time.Millisecond

// A parked header wait whose own process a Hold keeps outlives its capture's
// evidence deadline and still answers the next change.
func TestMessagesParkedHeadersHeldObserverOutlivesEvidenceExpiry(t *testing.T) {
	f := messagesObserveFixture(t)
	f.run.d.now = time.Now
	w := mailboxBaselineWaits(t, f, 1, msg.ViewHeaders)[0]
	before, err := w.receiver.Wait("", w.name, msg.ViewHeaders, "", "", 0)
	if err != nil || before.Outcome != msg.OutcomePage {
		t.Fatal(before, err)
	}
	ctx, cancel := context.WithCancel(f.run.ctx)
	receiver := *w.receiver
	receiver.ctx = watch.WithParkedWait(ctx, time.Time{})
	observer, outcome := receiver.messageObserver(w.name)
	if observer == nil {
		cancel()
		t.Fatal(outcome)
	}
	process := observer.process
	f.run.d.mu.Lock()
	f.run.d.instances["held-observer"] = applicationLease{owner: observer.subject, announcer: &process,
		hold: &applicationPresenceHold{instance: "held-observer", done: make(chan struct{})}}
	f.run.d.mu.Unlock()
	defer func() {
		f.run.d.mu.Lock()
		delete(f.run.d.instances, "held-observer")
		f.run.d.mu.Unlock()
	}()
	until := time.Now().Add(heldObservationWindow)
	proof := observer.pin
	observer.pin = mailboxExpiryPin{nativeInboxPeerCapture: proof, close: proof.Close, until: until}
	done, joined := make(chan mailboxBaselineResult, 1), make(chan struct{})
	go func() {
		defer close(joined)
		page := receiver.waitOnHeaders(observer, before.Revision, watch.MaxWait)
		done <- mailboxBaselineResult{page: page, at: time.Now()}
	}()
	defer func() { cancel(); <-joined }()
	mailboxBaselineAdmitted(t, f, 1)
	select {
	case result := <-done:
		t.Fatalf("held observation ended at its evidence deadline: %v", result.page)
	case <-time.After(time.Until(until) + 2*heldObservationWindow):
	}
	actor := messageActor{Account: f.otherSubject.Account, Program: f.otherProgram,
		ObservedProgram: f.otherSubject.Program, Application: "other-agent", Context: "source"}
	if sent := f.store.accept(f.run.ctx, actor, f.selfProgram, msg.SendRequest{To: "app:native-agent", Context: w.name,
		Kind: msg.KindNote, Body: "after evidence", IdempotencyKey: w.name + "-held",
		ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}, false, ""); sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	result := mailboxBaselineReceive(t, done)
	if result.page.Outcome != msg.OutcomePage || result.page.Revision == before.Revision || len(result.page.Headers) == 0 {
		t.Fatalf("held observation did not answer the change: %v", result.page)
	}
}
