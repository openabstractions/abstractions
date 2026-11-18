package main

import (
	"context"
	"errors"
	identity "github.com/openabstractions/abstraction-identity"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// oneTurnFixture is a closed retained chat with the start permit given and
// count more messages waiting beside the fixture's own. Its launch holds
// until the test releases it, and fails when fail is set.
type oneTurnFixture struct {
	h       *applicationsHost
	keys    []string
	calls   *atomic.Int32
	release chan struct{}
	fail    atomic.Bool
	end     func()
}

func newOneTurnFixture(t *testing.T, more int) *oneTurnFixture {
	t.Helper()
	h, key, r, calls, _ := chatStartFixture(t)
	h.messageStartSettings = func(context.Context, string) (messageStartSettings, error) {
		return messageStartSettings{Questions: true, Receiver: true, PerHour: 10}, nil
	}
	allowMessageStartFixture(t, h, key, r)
	h.messageStarts.wait()
	// The permit question took no start; the fixture's message starts afresh.
	if err := h.messages.updateMessageNotice(t.Context(), key, r.Token, func(record *messageRecord) { record.Start = nil }); err != nil {
		t.Fatal(err)
	}
	forgetRunningReceiver(t, h)
	f := &oneTurnFixture{h: h, keys: []string{key}, calls: calls, release: make(chan struct{})}
	request, err := decodeRetainedMessageRequest(r.Spec)
	if err != nil {
		t.Fatal(err)
	}
	for i := range more {
		next := *request
		next.IdempotencyKey = request.IdempotencyKey + "-" + string(rune('a'+i))
		next.Body = next.IdempotencyKey
		// Waiting messages live long enough for the doubling gaps.
		next.ExpiresUnixMs = time.Now().Add(waitingMessageLife).UnixMilli()
		next.AnswerByUnixMs = next.ExpiresUnixMs
		if got := h.messages.accept(t.Context(), r.Actor, r.Receiver, next, false, ""); got.Outcome != msg.OutcomeSent {
			t.Fatal(got)
		}
		f.keys = append(f.keys, h.messages.key(r.Actor, next.IdempotencyKey))
	}
	calls.Store(0)
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(f.release) }); h.messageStarts.wait() })
	h.directory.launchMessageStart = func(ctx context.Context, _ applicationMessageStartRequest, _ func(context.Context) error) error {
		calls.Add(1)
		select {
		case <-f.release:
		case <-ctx.Done():
		}
		if f.fail.Load() {
			return errors.New("the turn ended with exit status 1")
		}
		return nil
	}
	f.end = func() { once.Do(func() { close(f.release) }); h.messageStarts.wait(); forgetRunningReceiver(t, h) }
	return f
}

func (f *oneTurnFixture) progress(t *testing.T, key string) error {
	t.Helper()
	r, err := f.h.messages.readRecord(t.Context(), key)
	if err != nil || r == nil {
		t.Fatal(key, err)
	}
	err = f.h.progressMessageStart(t.Context(), key, r)
	if err != nil && !errors.Is(err, errMessageStartLater) && !errors.Is(err, errMessageChatHeld) {
		t.Fatal(err)
	}
	return err
}

// claimed counts the messages whose start was claimed: each claim is one
// launch, which runs as its own task.
func (f *oneTurnFixture) claimed(t *testing.T) int {
	t.Helper()
	n := 0
	for _, key := range f.keys {
		if r, err := f.h.messages.readRecord(t.Context(), key); err == nil && r != nil && r.Start != nil && r.Start.State != "" {
			n++
		}
	}
	return n
}

// Three messages to one closed chat that arrive together start one turn.
func TestClosedChatTwoMessagesOneWokenTurn(t *testing.T) {
	f := newOneTurnFixture(t, 2)
	var wg sync.WaitGroup
	for _, key := range f.keys {
		wg.Add(1)
		go func() { defer wg.Done(); _ = f.progress(t, key) }()
	}
	wg.Wait()
	if got := f.claimed(t); got != 1 {
		t.Fatal("woken turns for one closed chat:", got)
	}
}

// A message that arrives while the chat's turn is starting joins it.
func TestMessageDuringWokenTurnJoinsIt(t *testing.T) {
	f := newOneTurnFixture(t, 1)
	_ = f.progress(t, f.keys[0])
	if err := f.progress(t, f.keys[1]); !errors.Is(err, errMessageChatHeld) {
		t.Fatal("the second message did not wait for the turn:", err)
	}
	if got := f.claimed(t); got != 1 {
		t.Fatal("woken turns:", got)
	}
}

// A message the turn left unread wakes the chat once more after the turn,
// and a turn that failed leaves the chat free for that start.
func TestUnreadAfterTurnWakesOnceMore(t *testing.T) {
	for _, failed := range []bool{false, true} {
		f := newOneTurnFixture(t, 1)
		f.fail.Store(failed)
		_ = f.progress(t, f.keys[0])
		_ = f.progress(t, f.keys[1])
		f.end()
		_ = f.progress(t, f.keys[1])
		f.h.messageStarts.wait()
		if got := f.calls.Load(); got != 2 {
			t.Fatalf("failed=%v: woken turns %d, want one more for the unread message", failed, got)
		}
	}
}

// wokenFor waits, until the test's deadline, for the progress loop to be
// woken for key, and reports whether it was.
func wokenFor(t *testing.T, h *applicationsHost, key string) bool {
	t.Helper()
	var until <-chan time.Time
	if deadline, ok := t.Deadline(); ok {
		until = time.After(time.Until(deadline) / 2)
	}
	for {
		select {
		case <-h.messages.progress.wake:
			records, _, _, _, _ := h.messages.progress.take()
			for id := range records {
				if id.key == key {
					return true
				}
			}
		case <-until:
			return false
		}
	}
}

// A message waiting behind the chat's turn is no failed attempt: when the
// turn ends without reading it, the turn's end wakes it and it starts.
func TestWaitingMessageStartsWhenTheTurnEnds(t *testing.T) {
	f := newOneTurnFixture(t, 1)
	_ = f.progress(t, f.keys[0])
	if err := f.progress(t, f.keys[1]); !errors.Is(err, errMessageChatHeld) {
		t.Fatal("the second message did not wait for the turn:", err)
	}
	select {
	case <-f.h.messages.progress.wake:
	default:
	}
	f.end()
	if !wokenFor(t, f.h, f.keys[1]) {
		t.Fatal("the turn's end did not wake the waiting message")
	}
	_ = f.progress(t, f.keys[1])
	f.h.messageStarts.wait()
	if got := f.calls.Load(); got != 2 {
		t.Fatal("woken turns:", got)
	}
}

// A woken turn's process ends by itself. An unsettled start of a closed chat
// whose process has ended is decided again, never marked as an app closed
// right after its start.
func TestEndedWokenTurnIsDecidedAgain(t *testing.T) {
	f := newOneTurnFixture(t, 0)
	_ = f.progress(t, f.keys[0])
	f.end()
	r, err := f.h.messages.readRecord(t.Context(), f.keys[0])
	if err != nil || r.Start == nil {
		t.Fatal(r, err)
	}
	if err := f.h.messages.updateMessageNotice(t.Context(), f.keys[0], r.Token, func(record *messageRecord) {
		record.Start.State, record.Start.Reason, record.Start.Again = "unknown", "", f.h.messages.now().UnixMilli()-1
		record.Start.HostPID, record.Start.HostStarted = 4242, f.h.messages.now().UnixNano()
	}); err != nil {
		t.Fatal(err)
	}
	saved := startedHostRunning
	startedHostRunning = func(identity.Process) bool { return false }
	t.Cleanup(func() { startedHostRunning = saved })
	r, _ = f.h.messages.readRecord(t.Context(), f.keys[0])
	if err := f.h.progressMessageStartSettled(t.Context(), f.keys[0], r); err != nil && !errors.Is(err, errMessageStartLater) {
		t.Fatal(err)
	}
	after, _ := f.h.messages.readRecord(t.Context(), f.keys[0])
	if after.Start != nil && after.Start.Reason == messageStartAppClosed {
		t.Fatal("the ended woken turn was marked app_closed")
	}
	if got := f.calls.Load(); got != 2 {
		t.Fatal("the start was not decided again:", got, after.Start)
	}
}

// A closed chat's turn that ends and leaves its message unread is started
// again after a gap that doubles from its last start, with no cap of its
// own; a restart keeps the gap, and a new message starts at once.
func TestUnreadWokenTurnGapsDouble(t *testing.T) {
	f := newOneTurnFixture(t, 2)
	f.end()
	now := time.Now()
	f.h.messages.now = func() time.Time { return now }
	f.h.directory.launchMessageStart = func(context.Context, applicationMessageStartRequest, func(context.Context) error) error {
		f.calls.Add(1)
		return nil
	}
	key := f.keys[1]
	var starts []int64
	turn := func(h *applicationsHost) {
		t.Helper()
		before := f.calls.Load()
		for range 4 {
			r, _ := h.messages.readRecord(t.Context(), key)
			if err := h.progressMessageStartSettled(t.Context(), key, r); err != nil && !errors.Is(err, errMessageStartLater) && !errors.Is(err, errMessageChatHeld) {
				t.Fatal(err)
			}
			forgetRunningReceiver(t, h)
			if f.calls.Load() > before {
				break
			}
			r, _ = h.messages.readRecord(t.Context(), key)
			if r.Start != nil && r.Start.Again > now.UnixMilli() {
				now = time.UnixMilli(r.Start.Again)
			}
		}
		if f.calls.Load() != before+1 {
			r, _ := h.messages.readRecord(t.Context(), key)
			t.Fatalf("start %d did not run once: %d, %+v", len(starts)+1, f.calls.Load()-before, r.Start)
		}
		starts = append(starts, now.UnixMilli())
	}
	for range 5 {
		turn(f.h)
	}
	for i := 1; i < len(starts); i++ {
		if gap, want := time.Duration(starts[i]-starts[i-1])*time.Millisecond, messageWokenFirstGap<<(i-1); gap != want {
			t.Fatalf("gap %d is %s, want %s", i, gap, want)
		}
	}
	restarted := &applicationsHost{directory: f.h.directory, messages: f.h.messages, messageRights: f.h.messageRights, ctx: f.h.ctx, cancel: f.h.cancel, messageStartSettings: f.h.messageStartSettings}
	turn(restarted)
	if gap, want := time.Duration(starts[5]-starts[4])*time.Millisecond, messageWokenFirstGap<<4; gap != want {
		t.Fatalf("the gap after the restart is %s, want %s", gap, want)
	}
	// A new message to the chat starts at once.
	before := f.calls.Load()
	r, _ := restarted.messages.readRecord(t.Context(), f.keys[2])
	if err := restarted.progressMessageStartSettled(t.Context(), f.keys[2], r); err != nil {
		t.Fatal(err)
	}
	if f.calls.Load() != before+1 {
		t.Fatal("a new message did not start at once")
	}
}

// startReservations counts the hourly starts held, spent ones included;
// the fixture's receiver has only key's starts.
func startReservations(t *testing.T, h *applicationsHost, key string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.directory.dir, applicationMessageStartsFile))
	if err != nil {
		return 0
	}
	v, err := decodeApplicationMessageStarts(raw)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range v.Reservations {
		if strings.HasPrefix(r.Message, key) || strings.HasPrefix(r.Message, "spent:") {
			n++
		}
	}
	return n
}

// A woken turn that starts and fails counts one try each time, keeps its
// hourly start and waits a gap in the future; its program coming and going
// in between starts nothing early.
func TestFailedWokenTurnsCountTriesAndHourlyStarts(t *testing.T) {
	f := newOneTurnFixture(t, 1)
	f.fail.Store(true)
	f.end()
	now := time.Now()
	f.h.messages.now = func() time.Time { return now }
	f.h.directory.now = func() time.Time { return now }
	key := f.keys[1]
	for i := 1; i <= 3; i++ {
		before := f.calls.Load()
		f.progress(t, key)
		f.h.messageStarts.wait()
		forgetRunningReceiver(t, f.h)
		if f.calls.Load() != before+1 {
			t.Fatalf("turn %d did not start", i)
		}
		r, _ := f.h.messages.readRecord(t.Context(), key)
		if r.Start == nil || r.Start.Tries != i || r.Start.Again <= now.UnixMilli() {
			t.Fatalf("after failed turn %d: %+v", i, r.Start)
		}
		// The program comes and goes: nothing starts before the gap.
		f.h.directory.recheckMessageReceiverLocked(r.Receiver)
		f.progress(t, key)
		f.h.messageStarts.wait()
		if f.calls.Load() != before+1 {
			t.Fatalf("a presence change started turn %d again before its gap", i)
		}
		now = time.UnixMilli(r.Start.Again)
	}
	if got := startReservations(t, f.h, key); got != 3 {
		raw, _ := os.ReadFile(filepath.Join(f.h.directory.dir, applicationMessageStartsFile))
		t.Fatalf("three failed turns hold %d hourly starts, want 3: %s", got, raw)
	}
}

// With an hourly limit of one, failed woken turns start once in the hour.
func TestFailedWokenTurnsKeepTheHourlyLimit(t *testing.T) {
	f := newOneTurnFixture(t, 1)
	f.h.messageStartSettings = func(context.Context, string) (messageStartSettings, error) {
		return messageStartSettings{Questions: true, Receiver: true, PerHour: 1}, nil
	}
	f.fail.Store(true)
	f.end()
	now := time.Now()
	f.h.messages.now = func() time.Time { return now }
	f.h.directory.now = func() time.Time { return now }
	key := f.keys[1]
	end := now.Add(time.Hour - time.Minute)
	for now.Before(end) {
		f.progress(t, key)
		f.h.messageStarts.wait()
		forgetRunningReceiver(t, f.h)
		r, _ := f.h.messages.readRecord(t.Context(), key)
		if r.Start == nil || r.Start.Again <= now.UnixMilli() {
			now = now.Add(messageWokenFirstGap)
			continue
		}
		now = time.UnixMilli(r.Start.Again)
	}
	if got := f.calls.Load(); got != 1 {
		t.Fatalf("%d starts in the hour, want one", got)
	}
}

// The runtime reads a busy refusal as a wait and any other unavailable
// answer, an older helper's included, as a turn that may have started.
func TestIntegrationWakeBusyIsAWait(t *testing.T) {
	for _, c := range []struct {
		reason string
		busy   bool
	}{{"unavailable:busy", true}, {"unavailable", false}, {"unavailable:other", false}} {
		text := applications.EncodeHostActivationResult(&applications.HostActivationResult{Outcome: applications.HostActivationOutcomeUnavailable, Reason: c.reason})
		if got := integrationWakeResult(text, "i"); got.Busy != c.busy || got.Unsupported {
			t.Fatalf("%q read as %+v", c.reason, got)
		}
	}
}

// A note to a closed chat that waits behind a running turn is decided again
// by its receiver's presence change, like a question: once the turn has
// ended, the change starts it.
func TestNoteBehindARunningTurnStartsByTheEvent(t *testing.T) {
	f := newOneTurnFixture(t, 0)
	// The person allowed notes to start a closed chat.
	f.h.messageStartSettings = func(context.Context, string) (messageStartSettings, error) {
		return messageStartSettings{Questions: true, Notes: true, Receiver: true, PerHour: 10}, nil
	}
	f.end()
	first, _ := f.h.messages.readRecord(t.Context(), f.keys[0])
	request, err := decodeRetainedMessageRequest(first.Spec)
	if err != nil {
		t.Fatal(err)
	}
	note := *request
	note.IdempotencyKey += "-note"
	note.Kind = msg.KindNote
	note.ExpiresUnixMs = time.Now().Add(noteLife).UnixMilli()
	note.AnswerByUnixMs = 0
	if got := f.h.messages.accept(t.Context(), first.Actor, first.Receiver, note, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := f.h.messages.key(first.Actor, note.IdempotencyKey)
	// The note's start was refused because the chat's program ran a turn:
	// it waits for the chat.
	f.h.directory.launchMessageStart = func(context.Context, applicationMessageStartRequest, func(context.Context) error) error {
		return errors.New("the turn ended with exit status 1")
	}
	f.progress(t, key)
	f.h.messageStarts.wait()
	forgetRunningReceiver(t, f.h)
	r, _ := f.h.messages.readRecord(t.Context(), key)
	if r.Start == nil {
		t.Fatal("the note took no start")
	}
	if err := f.h.messages.updateMessageNotice(t.Context(), key, r.Token, func(r *messageRecord) {
		r.Start.State, r.Start.Again, r.Start.Reason = messageStartWaiting, 0, "running"
	}); err != nil {
		t.Fatal(err)
	}
	// The note is one its receiver's presence change decides again.
	var row messageProgressRecord
	for _, ref := range f.h.messages.expiry.progressRefs() {
		if ref.Key == key {
			if row, err = f.h.progressMessageRecord(t.Context(), ref, newMessageProgressPass()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if want := strings.TrimPrefix(note.To, "app:"); row.waitingReceiver != want {
		t.Fatalf("the waiting note is decided again for %q, want its receiver %q", row.waitingReceiver, want)
	}
	// The presence change decides it again, and with the chat closed it
	// starts.
	calls := f.calls.Load()
	f.h.directory.launchMessageStart = func(context.Context, applicationMessageStartRequest, func(context.Context) error) error {
		f.calls.Add(1)
		return nil
	}
	f.progress(t, key)
	f.h.messageStarts.wait()
	if f.calls.Load() != calls+1 {
		r, _ := f.h.messages.readRecord(t.Context(), key)
		t.Fatalf("the waiting note did not start once the turn ended: %+v", r.Start)
	}
}

// A message's life in these tests is a record field, never a wait: a day
// outlasts every doubling gap, and an hour outlasts any one note's run.
const (
	waitingMessageLife = 24 * time.Hour
	noteLife           = time.Hour
)
