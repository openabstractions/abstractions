package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// chatReconnects is chatReconnecting with every read answered.
func chatReconnects(t *testing.T, d *applicationDirectory, application, chat string) bool {
	t.Helper()
	reconnecting, err := d.chatReconnecting(t.Context(), application, chat, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return reconnecting
}

// Where the running helpers cannot be listed, as on a platform whose
// identity answers ErrNoBinding, a chat without a live inbox reads closed
// and is decided as before: no message waits on a helper that is not
// known. Where a listed helper's end cannot be watched, the helper keeps the
// chat while a look finds it running: the chat is never closed because the
// system cannot watch.
func TestReconnectingWithoutProcessBindingDecidesAsBefore(t *testing.T) {
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	listed, watched := reconnectHelperProcesses, watchReconnectEnd
	t.Cleanup(func() { reconnectHelperProcesses, watchReconnectEnd = listed, watched })
	for _, c := range []struct {
		name         string
		list         func(context.Context, *applicationDirectory, string) ([]identity.Process, error)
		watch        func(context.Context, identity.Process) (<-chan struct{}, <-chan error, error)
		reconnecting bool
	}{
		{"list", func(context.Context, *applicationDirectory, string) ([]identity.Process, error) {
			return nil, fmt.Errorf("%w: listing", identity.ErrNoBinding)
		}, watched, false},
		{"watch", func(context.Context, *applicationDirectory, string) ([]identity.Process, error) {
			return []identity.Process{self}, nil
		}, func(context.Context, identity.Process) (<-chan struct{}, <-chan error, error) {
			return nil, nil, fmt.Errorf("%w: watching", identity.ErrNoBinding)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			reconnectHelperProcesses, watchReconnectEnd = c.list, c.watch
			d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
			if err != nil {
				t.Fatal(err)
			}
			if got := chatReconnects(t, d, "example", "chat-a"); got != c.reconnecting {
				t.Fatalf("the chat reads reconnecting %v, want %v", got, c.reconnecting)
			}
			if c.reconnecting {
				return
			}
			if live, why := d.messageReceiverLive(t.Context(), "example", "chat-a"); live || why != "receiver_not_connected" {
				t.Fatalf("the sender reads %v %q", live, why)
			}
		})
	}
}

// A launcher's roster settles its process as a reconnect candidate only
// when the roster is complete; an incomplete roster leaves it waiting.
func TestLauncherCompleteRosterSettles(t *testing.T) {
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	defer d.unlock()
	d.addReconnectCandidateLocked("example", self, d.now(), "", "running")
	d.launcherRosterLocked("example", self, false)
	if len(d.reconnect.candidates["example"]) != 1 {
		t.Fatal("an incomplete roster settled the launcher")
	}
	d.launcherRosterLocked("example", self, true)
	if len(d.reconnect.candidates["example"]) != 0 {
		t.Fatal("a complete roster left the launcher reconnecting")
	}
}

// A caller without an end of its own, as a pair question's choice of chat,
// asks while the app's running helpers cannot be read: it waits until the
// re-admission bound, and from then on the helper counts as gone.
func TestUnreadHelpersWithoutAnEndSettleAtTheBound(t *testing.T) {
	listed := reconnectHelperProcesses
	t.Cleanup(func() { reconnectHelperProcesses = listed })
	reconnectHelperProcesses = func(context.Context, *applicationDirectory, string) ([]identity.Process, error) {
		return nil, errors.New("the process list is unavailable")
	}
	d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.chatReconnecting(t.Context(), "example", "chat-a", time.Time{}); err == nil {
		t.Fatal("an unread helper list before the bound reads as no helper")
	}
	offset := d.opened.Add(reconnectBound).Sub(time.Now())
	d.mu.Lock()
	d.now = func() time.Time { return time.Now().Add(offset) }
	d.mu.Unlock()
	if waits, err := d.chatReconnecting(t.Context(), "example", "chat-a", time.Time{}); err != nil || waits {
		t.Fatalf("an unread helper list past the bound still holds the chat: %v %v", waits, err)
	}
}

// An open chat's helper whose app's place holds a new file Rights did not
// accept as the same app keeps its chat while the person is asked, however
// long the answer takes: nothing is started for the chat and nobody else is
// asked. The person's Allow follows the file and starts the bound in which
// the helper hands its chats over; past that bound the helper counts as gone.
func TestAskedFollowHoldsTheChatUntilTheAnswer(t *testing.T) {
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	d.mu.Lock()
	d.now = func() time.Time { return clock }
	if d.reconnect.scanned == nil {
		d.reconnect.scanned = map[string]bool{}
	}
	d.reconnect.scanned["example"] = true
	d.addReconnectCandidateLocked("example", self, clock, "", "running")
	d.reconnectFollowingLocked("example", self)
	d.reconnectsAskedLocked("example", "new-file-key")
	// A helper whose lease lapses while the person is asked waits too.
	lapsed := identity.Process{PID: self.PID + 1, StartTime: self.StartTime}
	d.addReconnectCandidateLocked("example", lapsed, clock, "", "running")
	if c := d.reconnect.candidates["example"][movedHelperProcessOf(lapsed)]; c == nil || !c.asked {
		t.Fatal("a helper that lost its chat while the person was asked does not wait for the answer")
	}
	delete(d.reconnect.candidates["example"], movedHelperProcessOf(lapsed))
	d.mu.Unlock()
	if !chatReconnects(t, d, "example", "chat-a") {
		t.Fatal("the chat of a helper whose new file waits for the person reads closed")
	}
	// The person answers long after any re-admission bound.
	d.mu.Lock()
	clock = clock.Add(10 * reconnectBound)
	d.settleReconnectAtBoundLocked()
	d.mu.Unlock()
	if !chatReconnects(t, d, "example", "chat-a") {
		t.Fatal("the bound ended the chat while the person was still asked")
	}
	d.mu.Lock()
	delete(d.followAsked, "example")
	d.reconnectsFollowedLocked("example")
	clock = clock.Add(reconnectBound / 2)
	d.settleReconnectAtBoundLocked()
	d.mu.Unlock()
	if !chatReconnects(t, d, "example", "chat-a") {
		t.Fatal("the Allow's follow ended the chat before its helper could hand it over")
	}
	d.mu.Lock()
	clock = clock.Add(reconnectBound)
	d.settleReconnectAtBoundLocked()
	d.mu.Unlock()
	if chatReconnects(t, d, "example", "chat-a") {
		t.Fatal("a helper that never came back after the follow still holds the chat")
	}
}

// A question about the app's new file that ends without the person's Allow,
// as Not now, an expired or a withdrawn question, ends the hold: the running
// helper keeps the chat for one re-admission bound from that end, and past
// it counts as gone.
func TestAskedFollowEndsOneBoundAfterNotNow(t *testing.T) {
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "example.exe")
	clock := time.Now()
	d.mu.Lock()
	d.now = func() time.Time { return clock }
	if d.unconfirmed == nil {
		d.unconfirmed = map[string]selfMark{}
	}
	d.unconfirmed["example"] = selfMark{Program: program}
	if d.reconnect.scanned == nil {
		d.reconnect.scanned = map[string]bool{}
	}
	d.reconnect.scanned["example"] = true
	d.addReconnectCandidateLocked("example", self, clock, "", "running")
	d.reconnectsAskedLocked("example", "new-image")
	clock = clock.Add(10 * reconnectBound)
	d.mu.Unlock()
	d.reconnectsAnsweredProgram(t.Context(), program, "new-image")
	if !chatReconnects(t, d, "example", "chat-a") {
		t.Fatal("Not now ended the chat at once instead of after one bound")
	}
	d.mu.Lock()
	clock = clock.Add(reconnectBound)
	d.mu.Unlock()
	if chatReconnects(t, d, "example", "chat-a") {
		t.Fatal("after Not now the helper still holds the chat past its bound")
	}
}

// A helper whose chat inbox ended while it ran holds that chat, however long
// the chat takes to open again: its own proof inbox opening again and any
// number of re-admission bounds leave the chat waiting. The chat opens again
// in another process, as the next release's, and is held no more. Another
// chat of the app was never held.
func TestEndedChatStaysHeldUntilItOpensAgain(t *testing.T) {
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	d.mu.Lock()
	d.now = func() time.Time { return clock }
	if d.reconnect.scanned == nil {
		d.reconnect.scanned = map[string]bool{}
	}
	d.reconnect.scanned["example"] = true
	// Found running at the runtime's start, the helper holds every chat
	// of its app; its chat inbox ended while it ran.
	d.addReconnectCandidateLocked("example", self, clock, "", "running")
	d.addReconnectCandidateLocked("example", self, clock, "chat-a", "running")
	d.mu.Unlock()
	if !chatReconnects(t, d, "example", "chat-a") || !chatReconnects(t, d, "example", "chat-b") {
		t.Fatal("a helper found running does not hold the app's chats")
	}
	d.mu.Lock()
	d.reconnectOpenedLocked("example", "native-proof-2", self)
	clock = clock.Add(10 * reconnectBound)
	d.settleReconnectAtBoundLocked()
	d.mu.Unlock()
	if !chatReconnects(t, d, "example", "chat-a") {
		t.Fatal("the helper's own re-admission or a bound ended the chat it held")
	}
	if chatReconnects(t, d, "example", "chat-b") {
		t.Fatal("a re-admitted helper still holds a chat it never held")
	}
	next := runningOtherProcess(t)
	d.mu.Lock()
	d.reconnectOpenedLocked("example", "chat-a", next)
	d.mu.Unlock()
	if chatReconnects(t, d, "example", "chat-a") {
		t.Fatal("the chat opened in the next release's running process is still held")
	}
	d.mu.Lock()
	d.reconnectHandedEndLocked("example", "chat-a", next, "the chat's new helper read it")
	left := len(d.reconnect.candidates["example"])
	d.mu.Unlock()
	if left != 0 {
		t.Fatalf("the next release's process settled with the chat and its old helper is still a candidate (%d candidates)", left)
	}
}

// runningOtherProcess is a process other than this one that runs for the
// whole test: the one that started this test binary.
func runningOtherProcess(t *testing.T) identity.Process {
	t.Helper()
	parent, err := identity.ParentProcess()
	if err != nil || !identity.ProcessInstanceRunning(parent) {
		t.Skipf("this platform reads no running parent process: %v", err)
	}
	return parent
}

// A refused helper's chat opened by a successor that ends before it keeps
// the chat, as a handover the host's helper tries again, goes back to the
// helper while it runs: nobody is asked and nothing is started for the
// chat's waiting messages. The successor that keeps the chat takes it.
func TestChatHandedToASuccessorThatEndsGoesBackToItsHelper(t *testing.T) {
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.reconnect.scanned = map[string]bool{"example": true}
	d.reconnectRetiredLocked(&nativeInbox{application: "example", context: "chat-a", process: self}, false, "refused")
	ended := identity.Process{PID: self.PID + 1, StartTime: self.StartTime.Add(-time.Hour)}
	if identity.ProcessInstanceRunning(ended) {
		d.mu.Unlock()
		t.Fatal("the ended successor names a running process")
	}
	d.reconnectOpenedLocked("example", "chat-a", ended)
	d.mu.Unlock()
	if !chatReconnects(t, d, "example", "chat-a") {
		t.Fatal("a successor that ended took the chat from the helper that still runs")
	}
	if chatReconnects(t, d, "example", "chat-b") {
		t.Fatal("the helper holds a chat it never served")
	}
	next := runningOtherProcess(t)
	d.mu.Lock()
	d.reconnectOpenedLocked("example", "chat-a", next)
	d.mu.Unlock()
	if chatReconnects(t, d, "example", "chat-a") {
		t.Fatal("the successor that runs did not take the chat")
	}
}

// A helper the app no longer admits, whose process keeps running and hands
// nothing on, holds its chat with no bound: the chat is still there when the
// app's next helper comes late, and that helper takes it over by opening it.
// A helper of another app opening a chat of the same name takes nothing. The
// end of the app's enrollment ends the hold. The hold's start and end each
// write a log line naming its cause.
func TestRefusedHelperHoldsItsChatUntilTheNextHelperOpensIt(t *testing.T) {
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	var logged lockedBuffer
	before := slog.Default()
	t.Cleanup(func() { slog.SetDefault(before) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	open := func(t *testing.T) (*applicationDirectory, *time.Time) {
		d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
		if err != nil {
			t.Fatal(err)
		}
		clock := time.Now()
		d.mu.Lock()
		defer d.unlock()
		d.now = func() time.Time { return clock }
		d.reconnect.scanned = map[string]bool{"example": true, "other": true}
		cause := nativeInboxRetireCause(nativeInboxAdmissionCheck{allowed: false})
		if cause != "refused" {
			t.Fatalf("a refusal is named %q", cause)
		}
		d.reconnectRetiredLocked(&nativeInbox{application: "example", context: "chat-a", process: self}, false, cause)
		return d, &clock
	}
	t.Run("next helper", func(t *testing.T) {
		d, clock := open(t)
		d.mu.Lock()
		*clock = clock.Add(10 * reconnectBound)
		d.settleReconnectAtBoundLocked()
		d.mu.Unlock()
		if !chatReconnects(t, d, "example", "chat-a") {
			t.Fatal("a bound ended the chat of a refused helper that still runs")
		}
		if chatReconnects(t, d, "example", "chat-b") {
			t.Fatal("a refused helper holds a chat it never served")
		}
		d.mu.Lock()
		d.reconnectOpenedLocked("other", "chat-a", identity.Process{PID: self.PID + 2, StartTime: self.StartTime})
		d.mu.Unlock()
		if !chatReconnects(t, d, "example", "chat-a") {
			t.Fatal("a helper of another app took the chat over")
		}
		next := runningOtherProcess(t)
		d.mu.Lock()
		d.reconnectOpenedLocked("example", "chat-a", next)
		d.mu.Unlock()
		if chatReconnects(t, d, "example", "chat-a") {
			t.Fatal("the app's next helper opened the chat and it is still held")
		}
		d.mu.Lock()
		d.reconnectHandedEndLocked("example", "chat-a", next, "the chat's new helper read it")
		left := len(d.reconnect.candidates["example"])
		d.mu.Unlock()
		if left != 0 {
			t.Fatalf("the app's next helper settled with the chat and the refused helper is still a candidate (%d candidates)", left)
		}
		for _, line := range []string{"a chat is held for its running helper", "a held chat is released"} {
			if !strings.Contains(logged.String(), line) || !strings.Contains(logged.String(), "cause=refused") {
				t.Fatalf("the log lacks %q with its cause:\n%s", line, logged.String())
			}
		}
	})
	t.Run("enrollment ends", func(t *testing.T) {
		d, _ := open(t)
		d.mu.Lock()
		d.reconnectsFollowMarksLocked(map[string]selfMark{}, map[string]selfMark{})
		d.mu.Unlock()
		if chatReconnects(t, d, "example", "chat-a") {
			t.Fatal("the end of the app's enrollment left the refused helper's chat held")
		}
	})
}

// A helper whose end cannot be watched and that holds a chat a message waits
// for is read again one re-admission bound after that message's decision:
// the progress loop wakes for it, and the helper's exit releases the chat.
// With no message waiting nothing is read.
func TestUnwatchableHelperIsReadAgainWhileAMessageWaits(t *testing.T) {
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	listed, watched := reconnectHelperProcesses, watchReconnectEnd
	t.Cleanup(func() { reconnectHelperProcesses, watchReconnectEnd = listed, watched })
	watchReconnectEnd = func(context.Context, identity.Process) (<-chan struct{}, <-chan error, error) {
		return nil, nil, fmt.Errorf("%w: watching", identity.ErrNoBinding)
	}
	d, err := openApplications(t.Context(), t.TempDir(), "acct", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }, admitEveryImage)
	if err != nil {
		t.Fatal(err)
	}
	ended := identity.Process{PID: self.PID + 1, StartTime: self.StartTime.Add(-time.Hour)}
	if identity.ProcessInstanceRunning(ended) {
		t.Fatal("the ended helper names a running process")
	}
	clock := time.Now()
	d.mu.Lock()
	d.now = func() time.Time { return clock }
	d.reconnect.scanned = map[string]bool{"example": true}
	d.addReconnectCandidateLocked("example", ended, clock, "chat-a", "refused")
	d.mu.Unlock()
	if at := d.nextReconnectBound(t.Context()); !at.IsZero() {
		t.Fatalf("a helper no message waits for is to be read at %v", at)
	}
	if !chatReconnects(t, d, "example", "chat-a") {
		t.Fatal("the helper whose end cannot be watched lost its chat at once")
	}
	at := d.nextReconnectBound(t.Context())
	if at.IsZero() {
		t.Fatal("the progress loop is never woken to read the helper a message waits for")
	}
	d.mu.Lock()
	clock = at
	d.settleReconnectAtBoundLocked()
	left := len(d.reconnect.candidates["example"])
	d.mu.Unlock()
	if left != 0 || chatReconnects(t, d, "example", "chat-a") {
		t.Fatalf("the helper's exit did not release the chat (%d candidates)", left)
	}
}
