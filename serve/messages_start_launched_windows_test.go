package main

import (
	"context"
	"errors"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// A real app process the start launched is in the record before the start's
// outcome: a runtime that restarts in between starts no second app while it
// lives.
func TestMessagesStartLaunchedAppSurvivesARuntimeRestart(t *testing.T) {
	h, key, r, _, _ := messagesStartProgressFixture(t)
	allowMessageStartFixture(t, h, key, r)
	h.messageStartSettings = func(context.Context, string) (messageStartSettings, error) {
		return messageStartSettings{Questions: true, Receiver: true, PerHour: 4}, nil
	}
	child := exec.Command("cmd.exe", "/d", "/c", "pause")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = child.Wait() })
	started := processCreated(t, child.Process.Pid)
	var calls atomic.Int32
	launched := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release); h.messageStarts.wait() })
	h.directory.launchMessageStart = func(ctx context.Context, request applicationMessageStartRequest, _ func(context.Context) error) error {
		if calls.Add(1) > 1 {
			return nil
		}
		if request.Launched != nil {
			request.Launched(child.Process.Pid, started)
		}
		close(launched)
		// The runtime is gone before the outcome: this task never returns
		// while the test runs.
		select {
		case <-ctx.Done():
		case <-release:
		}
		<-release
		return nil
	}
	if err := h.progressMessageStart(context.Background(), key, r); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, launched)
	forgetRunningReceiver(t, h)
	restarted := &applicationsHost{directory: h.directory, messages: h.messages, messageRights: h.messageRights, ctx: h.ctx, cancel: h.cancel, messageStartSettings: h.messageStartSettings}
	current := pastRetry(t, restarted, key)
	if current.Start.HostPID != child.Process.Pid {
		t.Fatalf("the launched app is not in the record: %+v", current.Start)
	}
	if err := restarted.progressMessageStart(context.Background(), key, current); err != nil && !errors.Is(err, errMessageStartLater) {
		t.Fatal(err)
	}
	restarted.messageStarts.wait()
	if calls.Load() != 1 {
		t.Fatal("a second app started while the first one runs", calls.Load())
	}
	// The app ends without opening the chat: the message waits for the
	// person to open it, and still no second app starts.
	_ = stdin.Close()
	_ = child.Wait()
	current = pastRetry(t, restarted, key)
	if err := restarted.progressMessageStartSettled(context.Background(), key, current); err != nil && !errors.Is(err, errMessageStartLater) {
		t.Fatal(err)
	}
	after, _ := restarted.messages.readRecord(context.Background(), key)
	if calls.Load() != 1 || after.Start == nil || after.Start.State != messageStartWaiting || after.Start.Reason != messageStartAppClosed {
		t.Fatalf("launches %d, start %+v", calls.Load(), after.Start)
	}
}

func processCreated(t *testing.T, pid int) time.Time {
	t.Helper()
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		t.Fatal(err)
	}
	return time.Unix(0, created.Nanoseconds())
}

func waitClosed(t *testing.T, ch chan struct{}) {
	t.Helper()
	if deadline, ok := t.Deadline(); ok {
		select {
		case <-ch:
		case <-time.After(time.Until(deadline)):
			t.Fatal("the start never launched")
		}
		return
	}
	<-ch
}

// A woken turn outlives a runtime restart. A message that arrives for the
// same chat after the restart starts no turn beside it, and the turn's end
// wakes it once.
func TestWokenTurnAfterRestartHoldsItsChat(t *testing.T) {
	f := newOneTurnFixture(t, 1)
	child := exec.Command("cmd.exe", "/d", "/c", "pause")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = child.Wait() })
	started := processCreated(t, child.Process.Pid)
	launched := make(chan struct{})
	held := f.h.directory.launchMessageStart
	f.h.directory.launchMessageStart = func(ctx context.Context, request applicationMessageStartRequest, authority func(context.Context) error) error {
		if f.calls.Load() == 0 && request.Launched != nil {
			request.Launched(child.Process.Pid, started)
			close(launched)
		}
		return held(ctx, request, authority)
	}
	_ = f.progress(t, f.keys[0])
	waitClosed(t, launched)
	// The runtime restarts: a fresh host over the same store.
	forgetRunningReceiver(t, f.h)
	restarted := &applicationsHost{directory: f.h.directory, messages: f.h.messages, messageRights: f.h.messageRights, ctx: f.h.ctx, cancel: f.h.cancel, messageStartSettings: f.h.messageStartSettings}
	r, _ := restarted.messages.readRecord(t.Context(), f.keys[1])
	if err := restarted.progressMessageStart(t.Context(), f.keys[1], r); !errors.Is(err, errMessageChatHeld) {
		t.Fatal("the message did not wait for the running turn:", err)
	}
	restarted.messageStarts.wait()
	if got := f.calls.Load(); got != 1 {
		t.Fatal("a second turn started beside the running one:", got)
	}
	select {
	case <-f.h.messages.progress.wake:
	default:
	}
	_ = stdin.Close()
	_ = child.Wait()
	if !wokenFor(t, restarted, f.keys[1]) {
		t.Fatal("the turn's end did not wake the waiting message")
	}
	// The first runtime's task ends too; the next launch returns at once.
	f.end()
	r, _ = restarted.messages.readRecord(t.Context(), f.keys[1])
	if err := restarted.progressMessageStartSettled(t.Context(), f.keys[1], r); err != nil && !errors.Is(err, errMessageStartLater) {
		t.Fatal(err)
	}
	if got := f.calls.Load(); got != 2 {
		t.Fatal("woken turns after the first ended:", got)
	}
}
